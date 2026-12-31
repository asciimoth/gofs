//go:build !ios

package native_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

// Run namespace changes in a second process. Each byte requests one
// atomic swap. Acknowledgement parks the actor until both trees have
// been inspected. A deadline bounds a blocked native exchange.
func unixExchange(t *testing.T, slot, peer string) func() error {
	deadline, cancel := context.WithTimeout(ctx, time.Minute)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(deadline, os.Args[0], "-test.run=^TestDarwinExchangeActor$", "--", slot, peer)
	cmd.Env = append(os.Environ(), "GOFS_DARWIN_ACTOR=1", "GORACE=atexit_sleep_ms=0")
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(in.Close(), cmd.Wait()); err != nil {
			t.Error(err)
		}
	})
	return func() error {
		var b [1]byte
		if _, err := in.Write(b[:]); err != nil {
			return err
		}
		if _, err := io.ReadFull(out, b[:]); err != nil {
			return err
		}
		if b[0] != 0 {
			return errors.New("exchange actor failed")
		}
		return nil
	}
}

func TestDarwinExchangeActor(t *testing.T) {
	if os.Getenv("GOFS_DARWIN_ACTOR") != "1" {
		return
	}
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != "--" {
		t.Fatal("missing exchange operands")
	}
	var b [1]byte
	for {
		_, err := io.ReadFull(os.Stdin, b[:])
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := unix.RenameatxNp(unix.AT_FDCWD, args[len(args)-2], unix.AT_FDCWD, args[len(args)-1], unix.RENAME_SWAP); err != nil {
			os.Stderr.WriteString(err.Error() + "\n")
			t.Fatal(err)
		}
		if _, err := os.Stdout.Write(b[:]); err != nil {
			t.Fatal(err)
		}
	}
}

// Once a parent is selected, even file creation uses that descriptor.
func unixMoveOutcomes(op string, link bool) (concurrent, afterSelection []string) {
	replacement := "B"
	if link {
		replacement = "symlink"
	}
	return []string{"A", replacement}, []string{"A"}
}

func unixMoveRefusal(op *gofs.OpError) string {
	if op.Code == gofs.ErrSymlink && op.Effect == gofs.EffectNone && (errors.Is(op, unix.ELOOP) || errors.Is(op, unix.ENOTDIR)) {
		return "symlink"
	}
	return ""
}

// Interrupt between the first and second directory lookups, before the
// final parent has been selected. Only the original tree contains "item".
// A fresh lookup must start over at the view and see the replacement.
func TestDarwinMidWalkMove(t *testing.T) {
	for _, replacement := range []string{"directory", "link"} {
		t.Run(replacement, func(t *testing.T) {
			host := localTempDir(t)
			slot, outside := host+"/view/slot", host+"/outside"
			for root, marker := range map[string]string{slot: "A", outside: "B"} {
				testfs.CheckMutation(t, os.MkdirAll(root+"/inner", 0700), nil)
				testfs.CheckMutation(t, os.WriteFile(root+"/inner/marker", []byte(marker), 0600), nil)
			}
			peer := outside
			if replacement == "link" {
				peer = host + "/link"
				testfs.CheckMutation(t, os.Symlink(outside, peer), nil)
			}
			swap := unixExchange(t, slot, peer)
			v := localView(t, host+"/view")
			testfs.OwnHandle(t, v)
			for _, operation := range []string{
				"Sub", "OpenDir", "Lstat", "Readlink", "Truncate", "Exclusive",
				"Mkdir", "CreateSymlink", "Remove", "Chmod", "Chown", "SetModTime",
				"RenameFrom", "RenameTo",
			} {
				t.Run(operation, func(t *testing.T) {
					// Run after the actor has restored the original tree.
					t.Cleanup(func() {
						for _, path := range []string{"/slot/inner/item", "/slot/inner/new", "/side"} {
							if err := os.Remove(host + "/view" + path); err != nil && !errors.Is(err, os.ErrNotExist) {
								t.Error(err)
							}
						}
					})
					item := slot + "/inner/item"
					if operation == "Readlink" {
						testfs.CheckMutation(t, os.Symlink("../literal", item), nil)
					} else {
						testfs.CheckMutation(t, os.WriteFile(item, []byte("original"), 0600), nil)
					}
					check := 1
					if operation == "Truncate" || operation == "Exclusive" {
						check++ // Open also checks before beginning its first attempt.
					}
					call := &unixSubmission{ctx, check, func() {
						testfs.CheckMutation(t, swap(), nil)
						t.Cleanup(func() { testfs.CheckMutation(t, swap(), nil) })
					}}
					checkMovedOperation(t, operation, v, call, peer+"/inner")
					if call.remaining > 0 {
						t.Fatal("the component walk did not reach its barrier")
					}
					other := slot
					if replacement == "link" {
						other = outside
					}
					entries, err := os.ReadDir(other + "/inner")
					if err != nil || len(entries) != 1 || entries[0].Name() != "marker" {
						t.Fatalf("replacement changed through moved walk: %v, %v", entries, err)
					}
					if data, err := os.ReadFile(other + "/inner/marker"); err != nil || string(data) != "B" {
						t.Fatal(string(data), err)
					}
					f, err := v.Open(ctx, gofs.MustPath("/slot/inner/marker"), gofs.OpenOptions{})
					if replacement == "link" {
						if f != nil {
							t.Fatal("fresh lookup followed the replacement link")
						}
						requireLocalError(t, err, gofs.ErrSymlink)
					} else if err != nil || raceContents(t, f) != "B" {
						t.Fatalf("fresh lookup missed replacement: %v", err)
					}
				})
			}
		})
	}
}

func checkMovedOperation(t *testing.T, op string, v gofs.FS, call context.Context, moved string) {
	t.Helper()
	dir := gofs.MustPath("/slot/inner")
	item := gofs.MustPath("/slot/inner/item")
	newPath := gofs.MustPath("/slot/inner/new")
	side := gofs.MustPath("/side")
	check := func(err error) {
		t.Helper()
		testfs.CheckMutation(t, err, nil)
	}
	switch op {
	case "Sub":
		child, err := v.Sub(call, dir)
		check(err)
		testfs.OwnHandle(t, child)
		if marker := raceMarker(t, child); marker != "A" {
			t.Fatal(marker)
		}
	case "OpenDir":
		d, err := v.OpenDir(call, dir)
		check(err)
		testfs.OwnHandle(t, d)
		names, err := d.ReadDir(ctx, -1)
		if err != nil || len(names) != 2 {
			t.Fatal(names, err)
		}
	case "Lstat":
		info, err := v.Lstat(call, item)
		if err != nil || !info.SizeKnown || info.Size != 8 {
			t.Fatal(info, err)
		}
	case "Readlink":
		target, err := v.Readlink(call, item)
		if err != nil || target.String() != "../literal" {
			t.Fatal(target, err)
		}
	case "Truncate", "Exclusive":
		path, name := item, "item"
		create := op == "Exclusive"
		if create {
			path, name = newPath, "new"
		}
		f, err := v.Open(call, path, gofs.OpenOptions{Write: true, Truncate: !create, Create: create, Exclusive: create})
		check(err)
		localClose(t, f)
		if info, err := os.Stat(moved + "/" + name); err != nil || info.Size() != 0 {
			t.Fatal(info, err)
		}
	case "Mkdir":
		check(v.Mkdir(call, newPath, gofs.CreateSecurity{}))
		if info, err := os.Stat(moved + "/new"); err != nil || !info.IsDir() {
			t.Fatal(info, err)
		}
	case "CreateSymlink":
		check(v.CreateSymlink(call, newPath, gofs.NewLinkTarget("../literal"), gofs.SymlinkOptions{}))
		if target, err := os.Readlink(moved + "/new"); err != nil || target != "../literal" {
			t.Fatal(target, err)
		}
	case "Remove":
		check(v.Remove(call, item))
		if _, err := os.Lstat(moved + "/item"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	case "Chmod":
		check(v.Chmod(call, item, 0400))
		if info, err := os.Stat(moved + "/item"); err != nil || info.Mode().Perm() != 0400 {
			t.Fatal(info, err)
		}
	case "Chown":
		info, err := v.Lstat(ctx, item)
		check(err)
		check(v.Chown(call, item, info.Owner, info.Group))
	case "SetModTime":
		stamp := time.Unix(1234567890, 0)
		check(v.SetModTime(call, item, stamp))
		if info, err := os.Stat(moved + "/item"); err != nil || !info.ModTime().Equal(stamp) {
			t.Fatal(info, err)
		}
	case "RenameFrom":
		check(v.Rename(call, item, side, gofs.RenameOptions{}))
		f, err := v.Open(ctx, side, gofs.OpenOptions{})
		check(err)
		testfs.CheckRemaining(t, f, "original")
		localClose(t, f)
	case "RenameTo":
		f, err := v.Open(ctx, side, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
		check(err)
		testfs.WriteBytes(t, f, []byte("published"))
		localClose(t, f)
		check(v.Rename(call, side, newPath, gofs.RenameOptions{}))
		if data, err := os.ReadFile(moved + "/new"); err != nil || string(data) != "published" {
			t.Fatal(string(data), err)
		}
	default:
		t.Fatalf("unknown operation %q", op)
	}
}

func TestDarwinWalkCancellation(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.Mkdir(host+"/first", 0700), nil)
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	cause := errors.New("stop before the missing second component")
	canceled, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	call := &unixSubmission{canceled, 1, func() { cancel(cause) }}
	p := gofs.MustPath("/first/missing/nested/file")
	err := v.Mkdir(call, p, gofs.CreateSecurity{})
	if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone || !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	requireLocalError(t, v.Mkdir(ctx, p, gofs.CreateSecurity{}), gofs.ErrNotExist)
}

// Replace a directory between the literal stat and AT_REMOVEDIR. ENOTDIR
// permits reselection, which must inspect and unlink the new link literally.
func TestDarwinRemoveReselectsLink(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.Mkdir(host+"/slot", 0700), nil)
	testfs.CheckMutation(t, os.Mkdir(host+"/target", 0700), nil)
	testfs.CheckMutation(t, os.Symlink("target", host+"/peer"), nil)
	swap := unixExchange(t, host+"/slot", host+"/peer")
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	call := &unixSubmission{ctx, 2, func() { testfs.CheckMutation(t, swap(), nil) }}
	testfs.CheckMutation(t, v.Remove(call, gofs.MustPath("/slot")), nil)
	if _, err := os.Lstat(host + "/slot"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, name := range []string{"/peer", "/target"} {
		if info, err := os.Lstat(host + name); err != nil || !info.IsDir() {
			t.Fatal(name, info, err)
		}
	}
}
