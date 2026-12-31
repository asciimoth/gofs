//go:build !ios

package native_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

const borrowSearchStage = "walk"
const borrowDirectoryFlags = unix.O_RDONLY
const borrowLinkFlags = unix.O_SYMLINK

func borrowTestModes() []int { return []int{unix.O_RDONLY} }

func localProfile() gofs.ConformanceProfile {
	profile := testfs.FullProfile
	profile.ByteNames = false
	profile.NoOwnerOnly = true
	profile.Chown = true
	return profile
}

func TestDarwinReadlinkDiagnostic(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.WriteFile(host+"/file", nil, 0600), nil)
	v := localView(t, host)
	defer localClose(t, v)
	target, err := v.Readlink(ctx, testfs.FilePath)
	requireLocalError(t, err, gofs.ErrNotSymlink)
	var op *gofs.OpError
	if target != (gofs.LinkTarget{}) || !errors.As(err, &op) || op.Op != "Readlink" ||
		op.Path != testfs.FilePath || op.Err != unix.EINVAL {
		t.Fatalf("expected one Readlink diagnostic with the native cause, got %q, %v", target, err)
	}
}

func TestDarwinResourceFork(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.WriteFile(host+"/report", []byte("original"), 0600), nil)
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	bad := gofs.MustPath("/report/..namedfork/rsrc")
	_, err := v.Lstat(ctx, bad)
	requireLocalError(t, err, gofs.ErrNotDir)
	f, err := v.Open(ctx, bad, gofs.OpenOptions{Write: true, Truncate: true, Create: true})
	if f != nil {
		t.Fatal("opened resource fork")
	}
	requireLocalError(t, err, gofs.ErrNotDir)
	requireLocalError(t, v.Remove(ctx, bad), gofs.ErrNotDir)
	requireLocalError(t, v.Rename(ctx, gofs.MustPath("/report"), bad, gofs.RenameOptions{}), gofs.ErrNotDir)
	for _, dir := range []string{"/real", "/real/..namedfork"} {
		testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath(dir), gofs.CreateSecurity{}), nil)
	}
	p := gofs.MustPath("/real/..namedfork/rsrc")
	f, err = v.Open(ctx, p, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
	testfs.CheckMutation(t, err, nil)
	testfs.WriteBytes(t, f, []byte("ordinary"))
	localClose(t, f)
	sub, err := v.Sub(ctx, p.Parent())
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, sub)
	f, err = sub.Open(ctx, gofs.MustPath("/rsrc"), gofs.OpenOptions{})
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, f)
	testfs.CheckRemaining(t, f, "ordinary")
}

func TestDarwinBoundCursor(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.Mkdir(host+"/d", 0700), nil)
	for _, name := range []string{"first", "second"} {
		testfs.CheckMutation(t, os.WriteFile(host+"/d/"+name, []byte("original"), 0600), nil)
	}
	v := localView(t, host)
	p := gofs.MustPath("/d")
	child, err := v.Sub(ctx, p)
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, child)
	first, err := v.OpenDir(ctx, p)
	testfs.CheckMutation(t, err, nil)
	second, err := child.OpenDir(ctx, gofs.Root())
	testfs.CheckMutation(t, err, nil)
	for _, d := range []gofs.Dir{first, second} {
		if batch, err := d.ReadDir(ctx, 1); err != nil || len(batch) != 1 || batch[0].Info.Size != 8 {
			t.Fatal(batch, err)
		}
	}
	localClose(t, first)
	localClose(t, v)
	testfs.CheckMutation(t, os.Rename(host+"/d", host+"/away"), nil)
	testfs.CheckMutation(t, os.Mkdir(host+"/d", 0700), nil)
	for _, name := range []string{"first", "second"} {
		testfs.CheckMutation(t, os.WriteFile(host+"/d/"+name, []byte("other"), 0600), nil)
	}
	batch, err := second.ReadDir(ctx, -1)
	localClose(t, second)
	if err != nil || len(batch) != 1 || batch[0].Info.Size != 8 {
		t.Fatal(batch, err)
	}
	f, err := child.Open(ctx, gofs.MustPath("/first"), gofs.OpenOptions{})
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, f)
	testfs.CheckRemaining(t, f, "original")
}

// Vary case and normalization independently. Verify the volume's actual
// bindings as well as the stored spellings under both rename policies.
func TestDarwinRenameAliases(t *testing.T) {
	for _, pair := range [][2]string{{"File", "file"}, {"e\u0301", "é"}, {"a", "b"}} {
		t.Run(pair[0], func(t *testing.T) {
			host := localTempDir(t)
			a, b := host+"/"+pair[0], host+"/"+pair[1]
			testfs.CheckMutation(t, os.WriteFile(a, []byte("a"), 0600), nil)
			if pair[0] == "a" {
				testfs.CheckMutation(t, os.Link(a, b), nil)
			}
			if _, err := os.Lstat(b); errors.Is(err, os.ErrNotExist) {
				testfs.CheckMutation(t, os.WriteFile(b, []byte("b"), 0600), nil)
			} else if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadDir(host)
			testfs.CheckMutation(t, err, nil)
			source, err := os.Lstat(a)
			testfs.CheckMutation(t, err, nil)
			dest, err := os.Lstat(b)
			testfs.CheckMutation(t, err, nil)
			v := localView(t, host)
			testfs.OwnHandle(t, v)
			src, dst := gofs.MustPath("/"+pair[0]), gofs.MustPath("/"+pair[1])
			var replaceErr error
			if !os.SameFile(source, dest) {
				replaceErr = gofs.ErrNotSupported
			}
			for _, tc := range []struct {
				replace bool
				want    error
			}{{false, gofs.ErrExist}, {true, replaceErr}} {
				testfs.CheckMutation(t, v.Rename(ctx, src, dst, gofs.RenameOptions{Replace: tc.replace}), tc.want)
				for path, original := range map[string]os.FileInfo{a: source, b: dest} {
					current, err := os.Lstat(path)
					if err != nil || !os.SameFile(original, current) {
						t.Fatalf("Rename with Replace=%t changed %q: %v, %v", tc.replace, path, current, err)
					}
				}
			}
			after, err := os.ReadDir(host)
			if err != nil || len(after) != len(before) {
				t.Fatal(before, after, err)
			}
			cursor, err := v.OpenDir(ctx, gofs.Root())
			testfs.CheckMutation(t, err, nil)
			batch, err := cursor.ReadDir(ctx, -1)
			localClose(t, cursor)
			if err != nil || len(batch) != len(before) {
				t.Fatal(batch, before, err)
			}
			names := make([]string, len(batch))
			for i, entry := range batch {
				names[i] = entry.Name.String()
			}
			slices.Sort(names) // os.ReadDir sorts by filename.
			for i, entry := range after {
				if before[i].Name() != entry.Name() || names[i] != entry.Name() {
					t.Fatal(before, after, names)
				}
			}
			t.Logf("stored %q, lookup %q, entries %d", before[0].Name(), pair[1], len(before))
		})
	}
}

// Probe case and normalization independently. An exact spelling is the
// positive control even on volumes where both alternate names are distinct.
var darwinDirectoryNames = [][2]string{{"Folder", "folder"}, {"e\u0301", "é"}, {"same", "same"}}

func TestDarwinRenameIntoAlias(t *testing.T) {
	for i, pair := range darwinDirectoryNames {
		t.Run(pair[0], func(t *testing.T) {
			checkDarwinRenameAncestry(t, byte(i), 0, 0)
			checkDarwinRenameAncestry(t, byte(i), 2, 3)
		})
	}
}

func FuzzDarwinRenameAncestry(f *testing.F) {
	for i := range darwinDirectoryNames {
		f.Add(byte(i), byte(0), byte(0))
		f.Add(byte(i), byte(1), byte(2))
	}
	f.Fuzz(checkDarwinRenameAncestry)
}

func checkDarwinRenameAncestry(t *testing.T, index, prefixDepth, depth byte) {
	t.Helper()
	pair := darwinDirectoryNames[int(index)%len(darwinDirectoryNames)]
	base := strings.Repeat("/parent", int(prefixDepth%5)) + "/"
	tail := strings.Repeat("/nested", int(depth%6))
	host := localTempDir(t)
	src := gofs.MustPath(base + pair[0])
	alias := base + pair[1]
	dst := gofs.MustPath(alias + tail + "/child")
	first := host + src.String()
	testfs.CheckMutation(t, os.MkdirAll(first+tail+"/empty", 0700), nil)
	testfs.CheckMutation(t, os.WriteFile(first+tail+"/file", []byte("original"), 0600), nil)
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	_, err := os.Lstat(host + alias)
	if errors.Is(err, os.ErrNotExist) {
		// Distinct spellings on this volume permit an ordinary move.
		testfs.CheckMutation(t, os.MkdirAll(host+alias+tail, 0700), nil)
		testfs.CheckMutation(t, v.Rename(ctx, src, dst, gofs.RenameOptions{}), nil)
		if _, err := os.Lstat(first); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		first = host + dst.String()
	} else {
		testfs.CheckMutation(t, err, nil)
		occupied := gofs.MustPath(alias + tail + "/file")
		empty := gofs.MustPath(alias + tail + "/empty")
		replace := gofs.RenameOptions{Replace: true}
		requireLocalError(t, v.Rename(ctx, src, dst, gofs.RenameOptions{}), gofs.ErrInvalidPath)
		requireLocalError(t, v.Rename(ctx, src, dst, replace), gofs.ErrInvalidPath)
		requireLocalError(t, v.Rename(ctx, src, occupied, gofs.RenameOptions{}), gofs.ErrExist)
		requireLocalError(t, v.Rename(ctx, src, occupied, replace), gofs.ErrInvalidPath)
		requireLocalError(t, v.Rename(ctx, occupied, src, replace), gofs.ErrIsDir)
		requireLocalError(t, v.Rename(ctx, empty, src, replace), gofs.ErrNotEmpty)
		if _, err := os.Lstat(host + dst.String()); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(first + tail + "/file"); err != nil || string(data) != "original" {
		t.Fatal(string(data), err)
	}
	if entries, err := os.ReadDir(first + tail + "/empty"); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestDarwinMetadata(t *testing.T) {
	host := localTempDir(t)
	v := localView(t, host)
	defer localClose(t, v)
	p := gofs.MustPath("/file")
	testfs.CheckMutation(t, os.WriteFile(host+"/file", []byte("original"), 0600), nil)
	// A dangling link exposes any accidental traversal during Chown.
	testfs.CheckMutation(t, os.Symlink("missing", host+"/link"), nil)
	for _, target := range []gofs.Path{p, gofs.Root(), gofs.MustPath("/link")} {
		name := host + target.String()
		var before, after unix.Stat_t
		testfs.CheckMutation(t, unix.Lstat(name, &before), nil)
		stamp := time.Unix(1234567890, 123456789)
		testfs.CheckMutation(t, v.SetModTime(ctx, target, stamp), nil)
		testfs.CheckMutation(t, unix.Lstat(name, &after), nil)
		if before.Atim != after.Atim || time.Unix(after.Mtim.Sec, after.Mtim.Nsec) != stamp {
			t.Fatal(before, after)
		}
		info, err := v.Lstat(ctx, target)
		testfs.CheckMutation(t, err, nil)
		testfs.CheckMutation(t, v.Chmod(ctx, target, info.Mode.Perm()), nil)
		testfs.CheckMutation(t, v.Chown(ctx, target, info.Owner, info.Group), nil)
		for _, id := range []string{"-1", "042", "4294967295", "4294967296"} {
			bad := info.Owner
			bad.Value.ID = id
			requireLocalError(t, v.Chown(ctx, target, bad, gofs.OptionalPrincipal{}), gofs.ErrNotSupported)
		}
	}
	for _, raw := range []string{"", "abc\x00tail", strings.Repeat("x", unix.PathMax)} {
		requireLocalError(t, v.CreateSymlink(ctx, gofs.MustPath("/bad"), gofs.NewLinkTarget(raw), gofs.SymlinkOptions{}), gofs.ErrInvalidLink)
	}
}

func TestDarwinSubstitution(t *testing.T) {
	for _, kind := range []string{"link", "directory", "fifo", "regular"} {
		for _, opts := range []gofs.OpenOptions{{Read: true}, {Write: true, Truncate: true}, {Read: true, Write: true, Append: true}} {
			t.Run(kind, func(t *testing.T) {
				host := localTempDir(t)
				v := localView(t, host)
				defer localClose(t, v)
				name := host + "/file"
				testfs.CheckMutation(t, os.WriteFile(name, []byte("original"), 0600), nil)
				// The second cancellation check separates stat from the data open.
				call := &unixSubmission{ctx, 2, func() {
					testfs.CheckMutation(t, os.Rename(name, host+"/old"), nil)
					var err error
					switch kind {
					case "link":
						err = os.Symlink("old", name)
					case "directory":
						err = os.Mkdir(name, 0700)
					case "fifo":
						err = unix.Mkfifo(name, 0600)
					case "regular":
						err = os.WriteFile(name, []byte("other"), 0600)
					}
					testfs.CheckMutation(t, err, nil)
				}}
				if kind == "fifo" {
					// Unblock even a regressed blocking open so the test can fail.
					done := make(chan struct{})
					timer := time.AfterFunc(5*time.Second, func() {
						defer close(done)
						t.Error("substituted FIFO blocked Open")
						if peer, err := os.OpenFile(name, os.O_RDWR|unix.O_NONBLOCK, 0); err == nil {
							peer.Close()
						}
					})
					defer func() {
						if !timer.Stop() {
							<-done
						}
					}()
				}
				f, err := v.Open(call, testfs.FilePath, opts)
				if kind != "regular" {
					if f != nil || err == nil {
						t.Fatal(f, err)
					}
					if _, effect := gofs.Classify(err); effect != gofs.EffectNone {
						t.Fatal(err)
					}
				} else {
					testfs.CheckMutation(t, err, nil)
					if opts.Read {
						testfs.CheckRemaining(t, f, "other")
					}
					if opts.Append {
						testfs.WriteBytes(t, f, []byte("!"))
					}
					localClose(t, f)
					want := "other"
					if opts.Append {
						want += "!"
					} else if opts.Truncate {
						want = ""
					}
					if data, err := os.ReadFile(name); err != nil || string(data) != want {
						t.Fatal(string(data), err)
					}
				}
				if data, err := os.ReadFile(host + "/old"); err != nil || string(data) != "original" {
					t.Fatal(string(data), err)
				}
			})
		}
	}
}

type darwinCollision struct {
	context.Context
	t      *testing.T
	name   string
	checks int
}

func (c *darwinCollision) Err() error {
	c.checks++
	if c.checks%2 == 0 {
		testfs.CheckMutation(c.t, os.WriteFile(c.name, []byte("winner"), 0600), nil)
	} else if c.checks > 1 {
		testfs.CheckMutation(c.t, os.Remove(c.name), nil)
	}
	return nil
}

func TestDarwinInsertionCollision(t *testing.T) {
	host := localTempDir(t)
	v := localView(t, host)
	name := host + "/file"
	o := gofs.OpenOptions{Create: true}
	f, err := v.Open(&darwinCollision{ctx, t, name, 0}, testfs.FilePath, o)
	if f != nil {
		t.Fatal(f)
	}
	requireLocalError(t, err, gofs.ErrConflict)
	if !errors.Is(err, unix.EEXIST) {
		t.Fatal(err)
	}
	testfs.CheckMutation(t, os.Remove(name), nil)
	call := &unixSubmission{ctx, 2, func() {
		testfs.CheckMutation(t, os.WriteFile(name, []byte("winner"), 0600), nil)
		localClose(t, v)
	}}
	f, err = v.Open(call, testfs.FilePath, o)
	testfs.CheckMutation(t, err, nil)
	testfs.CheckRemaining(t, f, "winner")
	localClose(t, f)
}

func FuzzDarwinNested(f *testing.F) {
	f.Add("test", []byte("file"), "../text", byte(2), uint16(0600))
	f.Add("é", []byte{}, strings.Repeat("x", 512), byte(1), uint16(0))
	f.Add("\u05fa", []byte("data"), "target", byte(2), uint16(0600))
	f.Add("\xff", []byte("x"), ".", byte(0), uint16(0777))
	f.Fuzz(func(t *testing.T, suffix string, payload []byte, text string, depth byte, perm uint16) {
		if len(suffix) > 96 || len(payload) > 65536 || len(text) > 800 || strings.ContainsAny(suffix, "/\x00") {
			return
		}
		// Bind via the caller's descriptor and close it before any lookup.
		root, err := os.Open(t.TempDir())
		testfs.CheckMutation(t, err, nil)
		v, err := native.OpenLocalFromFile(root, native.LocalOptions{})
		localClose(t, root)
		testfs.CheckMutation(t, err, nil)
		defer localClose(t, v)
		dir := ""
		for range int(depth%6) + 1 {
			dir += "/d"
			testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath(dir), gofs.CreateSecurity{}), nil)
		}
		p := gofs.MustPath(dir + "/f" + suffix)
		o := gofs.OpenOptions{Write: true, Read: true, Create: true, Exclusive: true, Security: gofs.CreateSecurity{Perm: gofs.WithMode(gofs.Mode(perm & 0777))}}
		h, err := v.Open(ctx, p, o)
		if err != nil {
			if code, effect := gofs.Classify(err); (code != gofs.ErrInvalidName && code != gofs.ErrNameTooLong) || effect != gofs.EffectNone {
				t.Fatal(err)
			}
			return
		}
		testfs.WriteBytes(t, h, payload)
		localClose(t, h)
		testfs.CheckMutation(t, v.Chmod(ctx, p, 0600), nil)
		child, err := v.Sub(ctx, p.Parent())
		testfs.CheckMutation(t, err, nil)
		defer localClose(t, child)
		dirInfo, err := child.Lstat(ctx, gofs.Root())
		testfs.CheckMutation(t, err, nil)
		testfs.CheckMutation(t, child.Chown(ctx, gofs.Root(), dirInfo.Owner, dirInfo.Group), nil)
		testfs.CheckMutation(t, child.Chmod(ctx, gofs.Root(), 0700), nil)
		stamp := time.Unix(1234567890, int64(perm))
		testfs.CheckMutation(t, child.SetModTime(ctx, gofs.Root(), stamp), nil)
		if got, err := v.Lstat(ctx, p.Parent()); err != nil || !got.ModTime.Equal(stamp) || got.Mode.Perm() != 0700 {
			t.Fatal(got, err)
		}
		leaf := gofs.MustPath("/f" + suffix)
		info, err := child.Lstat(ctx, leaf)
		if err != nil || !info.SizeKnown || info.Size != int64(len(payload)) {
			t.Fatal(info, err)
		}
		listing, err := v.OpenDir(ctx, p.Parent())
		testfs.CheckMutation(t, err, nil)
		batch, err := listing.ReadDir(ctx, int(depth))
		localClose(t, listing)
		if err != nil || len(batch) != 1 || batch[0].Info != info {
			t.Fatal(batch, err)
		}
		h, err = child.Open(ctx, leaf, gofs.OpenOptions{Read: true, Coherent: true})
		testfs.CheckMutation(t, err, nil)
		moved := gofs.MustPath("/moved")
		testfs.CheckMutation(t, v.Rename(ctx, p, moved, gofs.RenameOptions{Replace: depth%2 == 0}), nil)
		_, err = child.Lstat(ctx, leaf)
		requireLocalError(t, err, gofs.ErrNotExist)
		got, err := io.ReadAll(h)
		localClose(t, h)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatal(err)
		}
		link := gofs.MustPath(dir + "/link")
		err = v.CreateSymlink(ctx, link, gofs.NewLinkTarget(text), gofs.SymlinkOptions{})
		if text == "" || strings.ContainsRune(text, 0) {
			requireLocalError(t, err, gofs.ErrInvalidLink)
		} else {
			testfs.CheckMutation(t, err, nil)
			target, err := v.Readlink(ctx, link)
			if err != nil || target.String() != text {
				t.Fatal(target, err)
			}
			testfs.CheckMutation(t, v.Remove(ctx, link), nil)
		}
		testfs.CheckMutation(t, v.Remove(ctx, moved), nil)
	})
}

// Both parents are selected before the final cancellation check. Exchange
// their common ancestor in another process, leaving replacements for both
// operands. The rename must stay with the originals even after view close.
func TestDarwinRenameMovedParents(t *testing.T) {
	for _, replace := range []bool{false, true} {
		host := localTempDir(t)
		slot, peer := host+"/view/slot", host+"/other"
		for root, marker := range map[string]string{slot: "selected", peer: "replacement"} {
			for _, sub := range []string{"/from", "/to"} {
				testfs.CheckMutation(t, os.MkdirAll(root+sub, 0700), nil)
			}
			testfs.CheckMutation(t, os.WriteFile(root+"/from/a", []byte(marker), 0600), nil)
			if replace {
				testfs.CheckMutation(t, os.WriteFile(root+"/to/b", []byte("untouched"), 0600), nil)
			}
		}
		swap := unixExchange(t, slot, peer)
		v := localView(t, host+"/view")
		// Each parent walk checks cancellation once between components.
		call := &unixSubmission{ctx, 3, func() {
			testfs.CheckMutation(t, swap(), nil)
			localClose(t, v)
		}}
		err := v.Rename(call, gofs.MustPath("/slot/from/a"), gofs.MustPath("/slot/to/b"), gofs.RenameOptions{Replace: replace})
		testfs.CheckMutation(t, err, nil)
		check := func(name, want string) {
			t.Helper()
			got, err := os.ReadFile(name)
			if want == "" && errors.Is(err, os.ErrNotExist) {
				return
			}
			if want == "" || err != nil || string(got) != want {
				t.Fatalf("read %q = %q, %v, want %q", name, got, err, want)
			}
		}
		check(peer+"/to/b", "selected")
		check(peer+"/from/a", "")
		check(slot+"/from/a", "replacement")
		if replace {
			check(slot+"/to/b", "untouched")
		} else {
			check(slot+"/to/b", "")
		}
	}
}

// Validate cancellation on both sides of a leaf lookup, including the
// retry after an insertion collision. No completed change may be replayed.
func TestDarwinOpenInterrupted(t *testing.T) {
	for _, existing := range []bool{false, true} {
		for step := range byte(6) {
			checkDarwinInterrupted(t, existing, 0, step, "before")
			checkDarwinInterrupted(t, existing, 4, step, "before")
		}
	}
}

func FuzzDarwinOpenInterrupted(f *testing.F) {
	for _, existing := range []bool{false, true} {
		for step := range byte(6) {
			f.Add(existing, byte(4), step, "before")
		}
	}
	f.Fuzz(checkDarwinInterrupted)
}

func checkDarwinInterrupted(t *testing.T, existing bool, depth, step byte, original string) {
	t.Helper()
	original = original[:min(len(original), 4096)]
	host := localTempDir(t)
	depth %= 6
	dir := strings.Repeat("/dir", int(depth))
	testfs.CheckMutation(t, os.MkdirAll(host+dir, 0700), nil)
	p := gofs.MustPath(dir + "/file")
	name := host + p.String()
	v := localView(t, host)
	defer localClose(t, v)
	writeOriginal := func() {
		testfs.CheckMutation(t, os.WriteFile(name, []byte(original), 0600), nil)
	}
	if existing {
		writeOriginal()
	}
	// Open checks before the attempt, between parent components, before
	// the data open and finally before truncation or a collision retry.
	last := 3 + max(0, int(depth)-1)
	check := 1 + int(step)%last
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	call := &unixSubmission{canceled, check, cancel}
	if !existing && check == last {
		call.Context = &unixSubmission{canceled, last - 1, writeOriginal}
	}
	f, err := v.Open(call, p, gofs.OpenOptions{Create: true, Write: true, Truncate: true})
	if f != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(f, err)
	}
	if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone {
		t.Fatal(err)
	}
	if existing || check == last {
		if data, err := os.ReadFile(name); err != nil || string(data) != original {
			t.Fatal(string(data), err)
		}
	} else if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestDarwinExclusiveCollision(t *testing.T) {
	host := localTempDir(t)
	v := localView(t, host)
	defer localClose(t, v)
	name := host + "/file"
	call := &unixSubmission{ctx, 2, func() {
		testfs.CheckMutation(t, os.WriteFile(name, []byte("winner"), 0600), nil)
	}}
	f, err := v.Open(call, testfs.FilePath, gofs.OpenOptions{Create: true, Exclusive: true})
	if f != nil || !errors.Is(err, unix.EEXIST) {
		t.Fatal(f, err)
	}
	requireLocalError(t, err, gofs.ErrExist)
	if data, err := os.ReadFile(name); err != nil || string(data) != "winner" {
		t.Fatal(string(data), err)
	}
}

func TestDarwinRefusedNames(t *testing.T) {
	host := localTempDir(t)
	testfs.CheckMutation(t, os.WriteFile(host+"/file", nil, 0600), nil)
	v := localView(t, host)
	defer localClose(t, v)
	for name, want := range map[string]error{"\xff": gofs.ErrInvalidName, strings.Repeat("x", unix.PathMax): gofs.ErrNameTooLong} {
		p := gofs.MustPath("/" + name)
		requireLocalError(t, v.Mkdir(ctx, p, gofs.CreateSecurity{}), want)
		requireLocalError(t, v.Rename(ctx, testfs.FilePath, p, gofs.RenameOptions{Replace: true}), want)
		_, err := v.Lstat(ctx, gofs.MustPath("/"+name+"/file"))
		requireLocalError(t, err, want)
	}
	requireLocalError(t, v.Rename(ctx, testfs.FilePath, gofs.MustPath("/é"), gofs.RenameOptions{}), gofs.ErrNotSupported)
	entries, err := os.ReadDir(host)
	if err != nil || len(entries) != 1 || entries[0].Name() != "file" {
		t.Fatal(entries, err)
	}
}

func TestDarwinDeniedMutation(t *testing.T) {
	host := localTempDir(t)
	v := localView(t, host)
	defer localClose(t, v)
	file := host + "/file"
	testfs.CheckMutation(t, os.WriteFile(file, []byte("original"), 0400), nil)
	testfs.CheckMutation(t, os.Chmod(host, 0500), nil)
	defer os.Chmod(host, 0700)
	if unix.Access(host, unix.W_OK) == nil || unix.Access(file, unix.W_OK) == nil {
		t.Skip("test credentials can bypass write restrictions")
	}
	p := testfs.FilePath
	requireLocalError(t, v.Rename(ctx, p, p, gofs.RenameOptions{}), gofs.ErrPermission)
	requireLocalError(t, v.Remove(ctx, p), gofs.ErrPermission)
	for _, name := range []string{"/file", "/missing"} {
		f, err := v.Open(ctx, gofs.MustPath(name), gofs.OpenOptions{Create: true, Write: true, Truncate: true})
		code, effect := gofs.Classify(err)
		if f != nil || code != gofs.ErrPermission || !errors.Is(err, unix.EACCES) && !errors.Is(err, unix.EPERM) {
			t.Fatal(f, err)
		}
		if name == "/file" && effect != gofs.EffectNone {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "original" {
		t.Fatal(string(data), err)
	}
	if _, err := os.Lstat(host + "/missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}
