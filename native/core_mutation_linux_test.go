package native_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

func FuzzLocalMutations(f *testing.F) {
	testfs.FuzzMutations(f, func(t *testing.T) gofs.FS { return localView(t, t.TempDir()) }, true)
}

// Between unlinkat and its directory retry the name can be reused.
// Removing the replacement as a file would lose an unrelated write.
func TestLocalRemoveReplacedDirectory(t *testing.T) {
	checkRemoveReplacement(t, []byte("replacement"))
}

func FuzzLocalRemoveReplacement(f *testing.F) {
	f.Add([]byte("replacement"))
	f.Fuzz(func(t *testing.T, data []byte) {
		checkRemoveReplacement(t, data[:min(len(data), 4096)])
	})
}

func checkRemoveReplacement(t *testing.T, data []byte) {
	t.Helper()
	host := t.TempDir()
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	testfs.CheckMutation(t, v.Mkdir(ctx, testfs.FilePath, gofs.CreateSecurity{}), nil)
	c := &beforeChange{Context: ctx}
	c.run = func() {
		c.run = func() {
			if err := os.Rename(host+"/file", host+"/moved"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(host+"/file", data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	err := v.Remove(c, testfs.FilePath)
	testfs.CheckMutation(t, err, gofs.ErrConflict)
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Fatal(err)
	}
	testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), string(data))
	if info, err := v.Lstat(ctx, gofs.MustPath("/moved")); err != nil || !info.IsDir() {
		t.Fatalf("moved directory = %+v, %v", info, err)
	}
}

func TestLocalLinkAndFileMetadata(t *testing.T) {
	dir := t.TempDir()
	v := localView(t, dir)
	testfs.OwnHandle(t, v)
	testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true})
	link := gofs.MustPath("/alias")
	testfs.CheckMutation(t, v.CreateSymlink(ctx, link, gofs.NewLinkTarget("file"), gofs.SymlinkOptions{}), nil)
	atime, mtime := time.Unix(1400000000, 123456789), time.Unix(1600000000, 987654321)
	if err := os.Chtimes(dir+"/file", atime, atime); err != nil {
		t.Fatal(err)
	}
	for _, p := range []gofs.Path{link, testfs.FilePath} {
		before, err := v.Lstat(ctx, p)
		if err != nil || !before.Owner.Set || !before.Group.Set {
			t.Fatalf("Lstat = %+v, %v", before, err)
		}
		bad := before.Group
		bad.Value.ID = "4294967295"
		testfs.CheckMutation(t, v.Chown(ctx, p, before.Owner, bad), gofs.ErrNotSupported)
		now, err := v.Lstat(ctx, p)
		if err != nil || now != before {
			t.Fatalf("refused Chown changed %v: %+v, %v", p, now, err)
		}
		testfs.CheckMutation(t, v.Chown(ctx, p, before.Owner, before.Group), nil)
		testfs.CheckMutation(t, v.SetModTime(ctx, p, mtime), nil)
		now, err = v.Lstat(ctx, p)
		if err != nil || !now.ModTimeKnown || !now.ModTime.Equal(mtime) || now.Owner != before.Owner || now.Group != before.Group || now.Mode != before.Mode {
			t.Fatalf("metadata %v: %+v, %v", p, now, err)
		}
		want := mtime
		if p == link {
			want = atime
		}
		checkHostTimes(t, dir+"/file", atime, want)
	}
	testfs.CheckMutation(t, v.Chmod(ctx, gofs.Root(), 0700), nil)
	if err := os.Chtimes(dir, atime, atime); err != nil {
		t.Fatal(err)
	}
	testfs.CheckMutation(t, v.SetModTime(ctx, gofs.Root(), mtime), nil)
	checkHostTimes(t, dir, atime, mtime)
}

func checkHostTimes(t *testing.T, path string, atime, mtime time.Time) {
	t.Helper()
	// The legacy stat syscall drops nanoseconds under s390x emulation.
	var st unix.Stat_t
	if err := unix.Fstatat(unix.AT_FDCWD, path, &st, 0); err != nil {
		t.Fatal(err)
	}
	if !time.Unix(st.Atim.Unix()).Equal(atime) || !time.Unix(st.Mtim.Unix()).Equal(mtime) {
		t.Fatalf("%s: timestamps %v %v, want %v %v", path, st.Atim, st.Mtim, atime, mtime)
	}
}

func TestLocalHardLinkRename(t *testing.T) {
	dir := t.TempDir()
	v := localView(t, dir)
	testfs.OwnHandle(t, v)
	testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("data"))
	if err := os.Link(dir+"/file", dir+"/alias"); err != nil {
		t.Fatal(err)
	}
	dst := gofs.MustPath("/alias")
	err := v.Rename(ctx, testfs.FilePath, dst, gofs.RenameOptions{})
	requireLocalError(t, err, gofs.ErrExist)
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Path != testfs.FilePath || op.NewPath != dst || op.Stage != "renameat" ||
		!errors.Is(err, syscall.EEXIST) || strings.Count(err.Error(), "Rename:") != 1 {
		t.Fatalf("rename diagnostic = %+v", op)
	}
	missing := gofs.MustPath("/missing/alias")
	err = v.Rename(ctx, testfs.FilePath, missing, gofs.RenameOptions{})
	requireLocalError(t, err, gofs.ErrNotExist)
	if !errors.As(err, &op) || op.Path != testfs.FilePath || op.NewPath != missing ||
		op.Stage != "destination parent" || !errors.Is(err, syscall.ENOENT) {
		t.Fatalf("destination diagnostic = %+v", op)
	}
	testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, dst, gofs.RenameOptions{Replace: true}), nil)
	for _, name := range []string{"/file", "/alias"} {
		data, err := os.ReadFile(dir + name)
		if err != nil || string(data) != "data" {
			t.Fatalf("%s after rename = %q, %v", name, data, err)
		}
	}
}

func TestLocalSameObjectRenameRequiresParentWrite(t *testing.T) {
	host := t.TempDir()
	v := localView(t, host)
	testfs.OwnHandle(t, v)
	if err := os.WriteFile(host+"/file", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(host+"/dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(host+"/file", host+"/dir/alias"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(host, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(host, 0700); err != nil {
			t.Error(err)
		}
	})
	if err := unix.Faccessat2(unix.AT_FDCWD, host, unix.W_OK, unix.AT_EACCESS); err == nil {
		t.Skip("credentials can write without the owner write bit")
	} else if err != unix.EACCES {
		t.Fatal(err)
	}
	for _, replace := range []bool{false, true} {
		testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, testfs.FilePath, gofs.RenameOptions{Replace: replace}), gofs.ErrPermission)
	}
	alias := gofs.MustPath("/dir/alias")
	testfs.CheckMutation(t, v.Rename(ctx, alias, testfs.FilePath, gofs.RenameOptions{Replace: true}), gofs.ErrPermission)
	testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, alias, gofs.RenameOptions{Replace: true}), gofs.ErrPermission)
	testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), "original")
	testfs.CheckMutation(t, v.Remove(ctx, alias), nil)
}

func TestLocalMutationDiagnostics(t *testing.T) {
	v := localView(t, t.TempDir())
	testfs.OwnHandle(t, v)
	testfs.CheckMutation(t, v.Mkdir(ctx, testfs.FilePath, gofs.CreateSecurity{}), nil)
	missing := gofs.MustPath("/missing")
	nested := gofs.MustPath("/missing/child")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		op, stage string
		path      gofs.Path
		code      error
		call      func(context.Context, gofs.Path) error
	}{
		{"Mkdir", "mkdirat", testfs.FilePath, gofs.ErrExist, func(c context.Context, p gofs.Path) error {
			return v.Mkdir(c, p, gofs.CreateSecurity{})
		}},
		{"CreateSymlink", "symlinkat", testfs.FilePath, gofs.ErrExist, func(c context.Context, p gofs.Path) error {
			return v.CreateSymlink(c, p, gofs.NewLinkTarget("target"), gofs.SymlinkOptions{})
		}},
		{"Remove", "unlinkat", missing, gofs.ErrNotExist, v.Remove},
		{"Rename", "source", missing, gofs.ErrNotExist, func(c context.Context, p gofs.Path) error {
			return v.Rename(c, p, p, gofs.RenameOptions{})
		}},
	} {
		t.Run(tc.op, func(t *testing.T) {
			check := func(c context.Context, p gofs.Path, stage string, code error) {
				t.Helper()
				err := tc.call(c, p)
				var failure *gofs.OpError
				if !errors.As(err, &failure) || failure.Op != tc.op || failure.Path != p ||
					failure.Stage != stage || failure.Code != code || failure.Effect != gofs.EffectNone {
					t.Fatalf("%s %q at %s = %+v, want code %v without effects", tc.op, p, stage, err, code)
				}
				if c.Err() != nil && !errors.Is(err, c.Err()) {
					t.Fatalf("lost cancellation: %v", err)
				}
			}
			check(canceled, tc.path, "context", nil)
			check(ctx, nested, "parent", gofs.ErrNotExist)
			check(ctx, tc.path, tc.stage, tc.code)
		})
	}
}

func TestLocalMutationLimits(t *testing.T) {
	dir := t.TempDir()
	v := localView(t, dir)
	testfs.OwnHandle(t, v)
	testfs.CheckMutation(t, v.Mkdir(ctx, testfs.FilePath, gofs.CreateSecurity{}), nil)
	long := gofs.MustPath("/" + strings.Repeat("x", unix.PathMax))
	for _, p := range []gofs.Path{long, gofs.MustPath("/" + strings.Repeat("x", 256))} {
		for _, err := range []error{
			v.Mkdir(ctx, p, gofs.CreateSecurity{}), v.Remove(ctx, p),
			v.Rename(ctx, p, testfs.FilePath, gofs.RenameOptions{}),
			v.Rename(ctx, testfs.FilePath, p, gofs.RenameOptions{}),
			v.CreateSymlink(ctx, p, gofs.NewLinkTarget("x"), gofs.SymlinkOptions{}),
		} {
			requireLocalError(t, err, gofs.ErrNameTooLong)
			if !errors.Is(err, syscall.ENAMETOOLONG) {
				t.Fatal(err)
			}
		}
	}
	testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
	for _, target := range []string{"", "\x00a", "a\x00b", strings.Repeat("t", unix.PathMax), strings.Repeat("t", unix.PathMax+1)} {
		err := v.CreateSymlink(ctx, testfs.FilePath, gofs.NewLinkTarget(target), gofs.SymlinkOptions{})
		requireLocalError(t, err, gofs.ErrInvalidLink)
		if errors.Is(err, syscall.ENAMETOOLONG) {
			t.Fatal("unrepresentable link text reached the filesystem")
		}
	}
	// A nonzero testfs.Control byte is ordinary link text.
	target := gofs.NewLinkTarget("\x01")
	testfs.CheckMutation(t, v.CreateSymlink(ctx, testfs.FilePath, target, gofs.SymlinkOptions{}), nil)
	if got, err := v.Readlink(ctx, testfs.FilePath); err != nil || got != target {
		t.Fatalf("one-byte target = %q, %v", got, err)
	}
	testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
	for _, security := range []gofs.CreateSecurity{{Perm: gofs.WithMode(0)}, {Access: gofs.OwnerOnly}} {
		requireLocalError(t, v.CreateSymlink(ctx, testfs.FilePath, gofs.NewLinkTarget("x"), gofs.SymlinkOptions{Security: security}), gofs.ErrNotSupported)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("remaining entries = %v, %v", entries, err)
	}
}

// The parent and basename each fit in a syscall, even when the complete
// relative operand needs one byte too many including the terminating NUL.
func TestLocalMutationPathLimit(t *testing.T) {
	v := localView(t, t.TempDir())
	testfs.OwnHandle(t, v)
	parent := ""
	for len(parent) < unix.PathMax-255 {
		parent += "/" + strings.Repeat("p", 250)
		testfs.CheckMutation(t, v.Mkdir(ctx, gofs.MustPath(parent), gofs.CreateSecurity{}), nil)
	}
	child := func(size int) gofs.Path {
		return gofs.MustPath(parent + "/" + strings.Repeat("x", size-len(parent)))
	}
	src := child(unix.PathMax - 1)
	testfs.CheckMutation(t, v.Mkdir(ctx, src, gofs.CreateSecurity{}), nil)
	for _, size := range []int{unix.PathMax, unix.PathMax + 1} {
		p := child(size)
		for _, err := range []error{
			v.Mkdir(ctx, p, gofs.CreateSecurity{}),
			v.Remove(ctx, p),
			v.CreateSymlink(ctx, p, gofs.NewLinkTarget("x"), gofs.SymlinkOptions{}),
			v.Rename(ctx, p, testfs.FilePath, gofs.RenameOptions{}),
			v.Rename(ctx, testfs.FilePath, p, gofs.RenameOptions{}),
			v.Rename(ctx, src, p, gofs.RenameOptions{}),
		} {
			requireLocalError(t, err, gofs.ErrNameTooLong)
			if !errors.Is(err, syscall.ENAMETOOLONG) {
				t.Fatal(err)
			}
		}
	}
	d, err := v.OpenDir(ctx, src.Parent())
	testfs.CheckMutation(t, err, nil)
	testfs.OwnHandle(t, d)
	entries, err := d.ReadDir(ctx, 0)
	base, _ := src.Base()
	if err != nil || len(entries) != 1 || entries[0].Name != base || !entries[0].Info.IsDir() {
		t.Fatalf("after refused mutations: %v, %v", entries, err)
	}
	testfs.CheckMutation(t, v.Remove(ctx, src), nil)
}

func FuzzLocalPathLimit(f *testing.F) {
	for _, size := range []uint16{256, unix.PathMax - 1, unix.PathMax, unix.PathMax + 1} {
		f.Add(size, byte('x'))
		f.Add(size, byte(0xff))
	}
	f.Fuzz(func(t *testing.T, length uint16, b byte) {
		if b == 0 || b == '/' {
			return
		}
		// Use a single component so both native NAME_MAX refusals and
		// whole-operand checks must give the same portable result.
		size := min(max(int(length), 256), unix.PathMax+1)
		p := gofs.MustPath("/" + strings.Repeat(string([]byte{b}), size))
		host := t.TempDir()
		v := localView(t, host)
		testfs.OwnHandle(t, v)
		testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("original"))
		testfs.CheckMutation(t, v.Rename(ctx, testfs.FilePath, p, gofs.RenameOptions{Replace: true}), gofs.ErrNameTooLong)
		testfs.CheckMutation(t, v.Remove(ctx, p), gofs.ErrNameTooLong)
		for _, exclusive := range []bool{false, true} {
			file, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: exclusive})
			if file != nil {
				file.Close()
				t.Fatalf("opened name of length %d", size)
			}
			testfs.CheckMutation(t, err, gofs.ErrNameTooLong)
		}
		testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), "original")
		if entries, err := os.ReadDir(host); err != nil || len(entries) != 1 {
			t.Fatalf("after refused changes: %v, %v", entries, err)
		}
	})
}

func TestLocalGeneratedSize(t *testing.T) {
	v := localView(t, "/proc")
	testfs.OwnHandle(t, v)
	f, err := v.Open(ctx, gofs.MustPath("/version"), gofs.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	testfs.OwnHandle(t, f)
	_, err = f.Size(ctx)
	requireLocalError(t, err, gofs.ErrNotSupported)
	if n, err := f.Read(make([]byte, 1)); n != 1 || err != nil {
		t.Fatalf("Read after Size = %d, %v", n, err)
	}
}

// Err runs after the descriptors have been selected, immediately before
// submission. Use it to put the move precisely between these steps.
type beforeChange struct {
	context.Context
	run func()
}

func (c *beforeChange) Err() error {
	if c.run != nil {
		fn := c.run
		c.run = nil
		fn()
	}
	return c.Context.Err()
}

// Move the selected entry and put a different file at the old name.
// Metadata updates must still reach the object selected before the move.
func TestLocalMetadataFollowsSelectedEntry(t *testing.T) {
	for _, op := range []string{"Chmod", "SetModTime"} {
		t.Run(op, func(t *testing.T) {
			host := t.TempDir()
			v := localView(t, host)
			testfs.OwnHandle(t, v)
			for _, name := range []string{"file", "replacement"} {
				if err := os.WriteFile(host+"/"+name, nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Stat(host + "/replacement")
			if err != nil {
				t.Fatal(err)
			}
			c := &beforeChange{ctx, func() {
				if err := os.Rename(host+"/file", host+"/moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(host+"/replacement", host+"/file"); err != nil {
					t.Fatal(err)
				}
			}}
			stamp := time.Unix(1234567890, 0)
			if op == "Chmod" {
				testfs.CheckMutation(t, v.Chmod(c, testfs.FilePath, 0400), nil)
			} else {
				testfs.CheckMutation(t, v.SetModTime(c, testfs.FilePath, stamp), nil)
			}
			moved, err := os.Stat(host + "/moved")
			if err != nil {
				t.Fatal(err)
			}
			if op == "Chmod" && moved.Mode().Perm() != 0400 || op == "SetModTime" && !moved.ModTime().Equal(stamp) {
				t.Fatalf("moved file mode %v, timestamp %v", moved.Mode(), moved.ModTime())
			}
			after, err := os.Stat(host + "/file")
			if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("replacement changed: %v, %v", after, err)
			}
		})
	}
}

func TestLocalMutationFollowsSelectedParents(t *testing.T) {
	for _, op := range []string{"mkdir", "symlink", "remove", "rename"} {
		t.Run(op, func(t *testing.T) {
			host := t.TempDir()
			root := host + "/view"
			for _, name := range []string{root, root + "/a", root + "/b"} {
				if err := os.Mkdir(name, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(root+"/a/source", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			v := localView(t, root)
			testfs.OwnHandle(t, v)
			c := &beforeChange{ctx, func() {
				for _, name := range []string{"/a", "/b"} {
					if err := os.Rename(root+name, host+name); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(root+name, 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(root+"/a/source", []byte("replacement"), 0600); err != nil {
					t.Fatal(err)
				}
			}}
			src, dst := gofs.MustPath("/a/source"), gofs.MustPath("/b/new")
			switch op {
			case "mkdir":
				testfs.CheckMutation(t, v.Mkdir(c, dst, gofs.CreateSecurity{}), nil)
				if st, err := os.Stat(host + "/b/new"); err != nil || !st.IsDir() {
					t.Fatalf("mkdir = %v, %v", st, err)
				}
			case "symlink":
				testfs.CheckMutation(t, v.CreateSymlink(c, dst, gofs.NewLinkTarget("../a/source"), gofs.SymlinkOptions{}), nil)
				if text, err := os.Readlink(host + "/b/new"); err != nil || text != "../a/source" {
					t.Fatalf("link = %q, %v", text, err)
				}
			case "remove":
				testfs.CheckMutation(t, v.Remove(c, src), nil)
				if _, err := os.Stat(host + "/a/source"); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("removed file: %v", err)
				}
			case "rename":
				testfs.CheckMutation(t, v.Rename(c, src, dst, gofs.RenameOptions{}), nil)
				if data, err := os.ReadFile(host + "/b/new"); err != nil || string(data) != "original" {
					t.Fatalf("rename = %q, %v", data, err)
				}
			}
			_, err := v.Lstat(ctx, dst)
			requireLocalError(t, err, gofs.ErrNotExist)
			f, err := v.Open(ctx, src, gofs.OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			testfs.OwnHandle(t, f)
			testfs.CheckRemaining(t, f, "replacement")
		})
	}
}

// Check only descriptors into this fixture. Other tests and the runtime
// can open and close unrelated descriptors during the scan.
func TestLocalMutationReleasesDescriptors(t *testing.T) {
	host := t.TempDir()
	v := localView(t, host)
	src, dst := gofs.MustPath("/a/child"), gofs.MustPath("/b/moved")
	for _, p := range []gofs.Path{src.Parent(), dst.Parent(), src} {
		testfs.CheckMutation(t, v.Mkdir(ctx, p, gofs.CreateSecurity{}), nil)
	}
	testfs.CheckMutation(t, v.Rename(ctx, src, dst, gofs.RenameOptions{}), nil)
	testfs.CheckMutation(t, v.Rename(ctx, src, dst, gofs.RenameOptions{}), gofs.ErrNotExist)
	testfs.CheckMutation(t, v.Rename(ctx, dst, dst, gofs.RenameOptions{}), nil)
	testfs.CheckMutation(t, v.CreateSymlink(ctx, src, gofs.NewLinkTarget("child"), gofs.SymlinkOptions{}), nil)
	if info, err := v.Lstat(ctx, src); err != nil || !info.IsSymlink() {
		t.Fatalf("Lstat = %+v, %v", info, err)
	}
	if target, err := v.Readlink(ctx, src); err != nil || target.String() != "child" {
		t.Fatalf("Readlink = %q, %v", target, err)
	}
	target, err := v.Readlink(ctx, dst)
	requireLocalError(t, err, gofs.ErrNotSymlink)
	var failure *gofs.OpError
	if target != (gofs.LinkTarget{}) || !errors.As(err, &failure) || failure.Op != "Readlink" ||
		failure.Path != dst || failure.Stage != "read link" {
		t.Fatalf("Readlink on directory = %q, %v", target, err)
	}
	testfs.CheckMutation(t, v.Remove(ctx, src), nil)
	testfs.CheckMutation(t, v.Chmod(ctx, dst, 0700), nil)
	testfs.CheckMutation(t, v.SetModTime(ctx, dst, time.Unix(1234567890, 0)), nil)
	testfs.CheckMutation(t, v.Chown(ctx, dst, gofs.WithPrincipal(gofs.PrincipalID{Authority: "foreign", Scheme: "user", ID: "1"}), gofs.OptionalPrincipal{}), gofs.ErrNotSupported)
	localClose(t, v)

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		path, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if errors.Is(err, os.ErrNotExist) {
			continue // The descriptor used by ReadDir has already closed.
		}
		if err != nil {
			t.Fatal(err)
		}
		if path == host || strings.HasPrefix(path, host+"/") {
			t.Errorf("descriptor %s still open on %q", entry.Name(), path)
		}
	}
}
