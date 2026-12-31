//go:build linux || (darwin && !ios)

package native_test

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
	"github.com/asciimoth/gofs/native"
)

// Exercise lookup precedence over a tree with a known entry of each kind.
// An arbitrary sequence can close the original view, or bind a fresh one.
func FuzzLocalLookup(f *testing.F) {
	// Bits 0..2 choose a fixture path. Bits 3..5 choose an operation.
	var all []byte
	for i := range 64 {
		all = append(all, byte(i))
	}
	f.Add(all)
	f.Add([]byte{0x70, 0x81, 0x9e, 0xa3})
	f.Fuzz(func(t *testing.T, ops []byte) {
		host := localTempDir(t)
		if err := os.Mkdir(host+"/d", 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(host+"/d/f", nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("d", host+"/s"); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(host+"/pipe", 0600); err != nil {
			t.Fatal(err)
		}
		v := localView(t, host)
		closed := false
		defer func() {
			if !closed {
				localClose(t, v)
			}
		}()
		paths := []string{"/", "/d", "/d/f", "/s", "/s/f", "/d/missing", "/d/f/x", "/pipe"}
		kinds := []gofs.Kind{gofs.KindDirectory, gofs.KindDirectory, gofs.KindFile, gofs.KindSymlink, 0, 0, 0, gofs.KindOther}
		pre := []error{nil, nil, nil, nil, gofs.ErrSymlink, gofs.ErrNotExist, gofs.ErrNotDir, nil}
		for _, b := range ops[:min(len(ops), 128)] {
			i := b & 7
			op := (b >> 3) & 7
			p := gofs.MustPath(paths[i])
			want := pre[i]
			c := ctx
			if b&64 != 0 {
				p = gofs.Path{}
				want = gofs.ErrInvalidPath
			}
			if closed && p.IsValid() {
				want = gofs.ErrClosed
			}
			if b&128 != 0 {
				c = nil
				want = gofs.ErrInvalidOptions
			}
			var err error
			switch op {
			case 0:
				var info gofs.Info
				info, err = v.Lstat(c, p)
				if want == nil && info.Kind != kinds[i] {
					t.Fatal(i, info)
				}
			case 1, 2:
				if want == nil && kinds[i] != gofs.KindDirectory {
					want = gofs.ErrNotDir
					if kinds[i] == gofs.KindSymlink {
						want = gofs.ErrSymlink
					}
				}
				if op == 1 {
					d, e := v.OpenDir(c, p)
					err = e
					if e == nil {
						localClose(t, d)
					} else if d != nil {
						t.Fatal(d)
					}
				} else {
					s, e := v.Sub(c, p)
					err = e
					if e == nil {
						localClose(t, s)
					} else if s != nil {
						t.Fatal(s)
					}
				}
			case 3, 4:
				// An explicit unmappable principal forbids every insertion.
				o := gofs.OpenOptions{Read: true, Create: true, Exclusive: op == 4, Security: gofs.CreateSecurity{Owner: gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "fixture", Scheme: "id", ID: "3"}}}}
				if want == nil {
					switch {
					case o.Exclusive:
						want = gofs.ErrExist
					case kinds[i] == gofs.KindDirectory:
						want = gofs.ErrIsDir
					case kinds[i] == gofs.KindSymlink:
						want = gofs.ErrSymlink
					case kinds[i] == gofs.KindOther:
						want = gofs.ErrNotSupported
					}
				} else if want == gofs.ErrNotExist {
					want = gofs.ErrNotSupported
				}
				h, e := v.Open(c, p, o)
				err = e
				if e == nil {
					localClose(t, h)
				} else if h != nil {
					t.Fatal(h)
				}
			case 5:
				err = v.Close()
				want = nil
				if closed {
					want = gofs.ErrClosed
				}
				closed = true
			case 6:
				if !closed {
					localClose(t, v)
				}
				v = localView(t, host)
				closed = false
				continue
			case 7:
				_, err = native.OpenLocal(host+paths[i]+"/.", native.LocalOptions{})
				want = gofs.ErrInvalidPath
			}
			if want == nil {
				if err != nil {
					t.Fatal(op, p, err)
				}
			} else {
				requireLocalError(t, err, want)
			}
		}
	})
}

// Exercise the core cases in a subview after a native move, name reuse
// and parent close. Every call must still start at the moved directory.
func FuzzLocalMovedSubview(f *testing.F) {
	cases := []string{
		"validation", "lookup", "lifetime", "directory", "independent-reads",
		"core-validation", "mutation-traversal", "namespace", "rename", "links", "metadata", "length",
		"scenario/git", "scenario/database", "scenario/rsync", "scenario/log-rotation",
		"rename-race", "overwrite", "nested-create", "exclusive-race",
		"append", "concurrent-append", "coherent-cursors",
	}
	profile := localProfile()
	if profile.ByteNames {
		cases = append(cases, "byte-names")
	}
	for i, name := range cases {
		f.Add(byte(i), name+"\xff")
	}
	f.Add(byte(0), "\u05fa")
	f.Fuzz(func(t *testing.T, index byte, suffix string) {
		suffix = suffix[:min(120, len(suffix))]
		if !profile.ByteNames {
			suffix = strings.ToValidUTF8(suffix, "_")
		}
		name := "view-" + strings.NewReplacer("/", "_", "\x00", "_").Replace(suffix)
		host := localTempDir(t)
		dir := host + "/" + name
		// A valid UTF-8 suffix can still be unrepresentable on APFS.
		// Use the same accepted name for the move and subsequent reuse.
		err := os.Mkdir(dir, 0700)
		if runtime.GOOS == "darwin" && errors.Is(err, syscall.EILSEQ) {
			name = "view-"
			dir = host + "/" + name
			err = os.Mkdir(dir, 0700)
		}
		if err != nil {
			t.Fatal(err)
		}
		seedLocalFixture(t, dir)
		parent := localView(t, host+"/")
		child, err := parent.Sub(ctx, gofs.MustPath("/"+name))
		localClose(t, parent)
		testfs.CheckMutation(t, err, nil)
		if err := os.Rename(dir, host+"/moved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		probe := &testfs.Control{Name: cases[int(index)%len(cases)]}
		ran := false
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			ran = true
			return child
		})
		if !ran {
			localClose(t, child)
			t.Fatalf("conformance case %q did not run", probe.Name)
		}
		if len(probe.Diagnostics) > 0 {
			t.Fatalf("%s: %v", probe.Name, probe.Diagnostics)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatalf("replacement changed: %v, %v", entries, err)
		}
	})
}

// Cancellation after parent selection must prevent submission. Directory
// removal also checks immediately before submitting AT_REMOVEDIR.
var cancelMutations = []string{
	"Mkdir", "Remove", "RemoveDirectory", "Rename", "CreateSymlink", "OpenExclusive",
	"Chmod", "Chown", "SetModTime",
}

func TestLocalCancelBeforeMutation(t *testing.T) {
	for _, op := range cancelMutations {
		t.Run(op, func(t *testing.T) {
			checkCanceledMutation(t, op, gofs.ErrNotExist)
		})
	}
}

func FuzzLocalMutationInterruption(f *testing.F) {
	for i := range cancelMutations {
		f.Add(byte(i), []byte("interrupted"))
	}
	f.Fuzz(func(t *testing.T, index byte, data []byte) {
		data = data[:min(len(data), 4096)]
		i := int(index) % len(cancelMutations)
		checkCanceledMutation(t, cancelMutations[i], errors.New(string(data)))
	})
}

func checkCanceledMutation(t *testing.T, op string, cause error) {
	t.Helper()
	host := localTempDir(t)
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	dir := gofs.MustPath("/dir")
	if op == "Remove" {
		// A directory would reach the second cancellation point even if
		// the initial unlink were submitted without checking the context.
		if err := os.WriteFile(host+"/dir", []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		testfs.CheckMutation(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{}), nil)
	}
	before, err := v.Lstat(ctx, dir)
	testfs.CheckMutation(t, err, nil)
	canceled, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	checks := 1
	if op == "RemoveDirectory" || op == "OpenExclusive" {
		checks++
	}
	c := &unixSubmission{canceled, checks, func() { cancel(cause) }}
	switch op {
	case "Chmod":
		err = v.Chmod(c, dir, 0500)
	case "Chown":
		err = v.Chown(c, dir, before.Owner, before.Group)
	case "SetModTime":
		err = v.SetModTime(c, dir, time.Unix(1234567890, 0))
	case "OpenExclusive":
		var h gofs.File
		h, err = v.Open(c, testfs.FilePath, gofs.OpenOptions{Create: true, Exclusive: true})
		if h != nil {
			t.Fatalf("canceled Open returned %v", h)
		}
	case "Mkdir":
		err = v.Mkdir(c, testfs.FilePath, gofs.CreateSecurity{})
	case "Remove", "RemoveDirectory":
		err = v.Remove(c, dir)
	case "Rename":
		err = v.Rename(c, dir, testfs.FilePath, gofs.RenameOptions{})
	case "CreateSymlink":
		err = v.CreateSymlink(c, testfs.FilePath, gofs.NewLinkTarget("missing"), gofs.SymlinkOptions{})
	}
	code, effect := gofs.Classify(err)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || code != nil || effect != gofs.EffectNone {
		t.Fatalf("%v: %v, %v", err, code, effect)
	}
	var failure *gofs.OpError
	wantOp, path := op, dir
	switch op {
	case "OpenExclusive":
		wantOp, path = "Open", testfs.FilePath
	case "Mkdir", "CreateSymlink":
		path = testfs.FilePath
	case "RemoveDirectory":
		wantOp = "Remove"
	}
	if !errors.As(err, &failure) || failure.Op != wantOp || failure.Path != path || failure.Stage != "context" {
		t.Fatalf("canceled %s diagnostic = %+v", op, failure)
	}
	if after, err := v.Lstat(ctx, dir); err != nil || after != before {
		t.Fatalf("entry changed after canceled %s: %+v, want %+v, error %v", op, after, before, err)
	}
	_, err = v.Lstat(ctx, testfs.FilePath)
	requireLocalError(t, err, gofs.ErrNotExist)
}

// Compare the overlapping namespace semantics after every step, including
// failures. The paths are siblings or children of a fixed parent so two
// independent lookup errors cannot compete for precedence.
func FuzzMutationAgreement(f *testing.F) {
	f.Add("dalbrARlRbU")
	f.Add("fbrRsacluh")
	f.Add("dosctruDS")
	f.Add("lTquhluru")
	f.Add("hobsdbrulrR")
	f.Add("flbsrRcutuo")
	f.Add("aw++bwafrRb+w")
	f.Add("alw+udw+ubf+tR")
	f.Fuzz(func(t *testing.T, program string) {
		if len(program) > 40 {
			program = program[:40]
		}
		memory, local := mem.NewMemory(), localView(t, localTempDir(t))
		testfs.OwnHandle(t, memory)
		testfs.OwnHandle(t, local)
		for _, v := range []gofs.FS{memory, local} {
			testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath("/dir"), gofs.CreateSecurity{}), nil)
		}
		paths := []gofs.Path{gofs.MustPath("/a"), gofs.MustPath("/dir/b"), gofs.MustPath("/c")}
		index := 0
		for i, op := range []byte(program) {
			if op == 'a' || op == 'b' || op == 'c' {
				index = int(op - 'a')
				continue
			}
			p, dst := paths[index], paths[(index+1)%len(paths)]
			expected := applyMutation(memory, op, p, dst)
			got := applyMutation(local, op, p, dst)
			code, _ := gofs.Classify(expected)
			if expected != nil && code == nil {
				t.Fatalf("step %d: memory error %v", i, expected)
			}
			// Darwin validates an unmappable principal or unsupported
			// mode after selecting the parent but before looking up
			// the leaf. Linux and memory select the leaf first.
			if runtime.GOOS == "darwin" && code == gofs.ErrNotExist && (op == 'h' || op == 'o') {
				code = gofs.ErrNotSupported
			}
			testfs.CheckMutation(t, got, code)
			for _, name := range paths {
				baseline, err := memory.Lstat(ctx, name)
				observed, nativeErr := local.Lstat(ctx, name)
				want, _ := gofs.Classify(err)
				testfs.CheckMutation(t, nativeErr, want)
				if observed.Kind != baseline.Kind || observed.SizeKnown != baseline.SizeKnown || observed.Size != baseline.Size {
					t.Fatalf("step %d at %v: memory %+v, local %+v", i, name, baseline, observed)
				}
				if observed.IsRegular() {
					want := mutationContents(t, memory, name)
					if got := mutationContents(t, local, name); got != want {
						t.Fatalf("step %d at %v: memory %q, local %q", i, name, want, got)
					}
				}
				if observed.IsSymlink() {
					a, err := memory.Readlink(ctx, name)
					b, other := local.Readlink(ctx, name)
					if a != b || err != nil || other != nil {
						t.Fatalf("link mismatch: %q, %v vs %q, %v", a, err, b, other)
					}
				}
			}
		}
	})
}

func mutationContents(t *testing.T, v gofs.FS, p gofs.Path) string {
	t.Helper()
	f, err := v.Open(ctx, p, gofs.OpenOptions{})
	testfs.CheckMutation(t, err, nil)
	// At most one byte per step, plus one to detect excess output.
	data, err := io.ReadAll(io.LimitReader(f, 41))
	localClose(t, f)
	testfs.CheckMutation(t, err, nil)
	return string(data)
}

func applyMutation(v gofs.FS, op byte, p, dst gofs.Path) error {
	switch op {
	case 'd':
		return v.Mkdir(ctx, p, gofs.CreateSecurity{Perm: gofs.WithMode(0700)})
	case 'l', 'L':
		return v.CreateSymlink(ctx, p, gofs.NewLinkTarget("../"+string(op)), gofs.SymlinkOptions{})
	case 'f':
		h, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true})
		if err != nil {
			return err
		}
		return h.Close()
	case 'w', '+':
		opts := gofs.OpenOptions{Create: true, Write: true, Truncate: op == 'w', Append: op == '+'}
		h, err := v.Open(ctx, p, opts)
		if err != nil {
			return err
		}
		_, err = h.Write([]byte{op})
		return errors.Join(err, h.Close())
	case 'r', 'R':
		return v.Rename(ctx, p, dst, gofs.RenameOptions{Replace: op == 'R'})
	case 's':
		return v.Rename(ctx, p, p, gofs.RenameOptions{})
	case 'h':
		return v.Chown(ctx, p, gofs.WithPrincipal(gofs.PrincipalID{Authority: "foreign", Scheme: "user", ID: "123"}), gofs.OptionalPrincipal{})
	case 't', 'T':
		return v.SetModTime(ctx, p, time.Unix(1500000000, int64(op)))
	case 'o':
		return v.Chmod(ctx, p, os.ModeDir)
	case 'u', 'U':
		return v.Remove(ctx, p)
	default:
		_, err := v.Readlink(ctx, p)
		return err
	}
}
