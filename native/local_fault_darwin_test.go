//go:build !ios

package native

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// Go 1.22 Stat can return an internal poll error for a closed file.
// Inspect the original wrapper directly, even for the invalid-fd case.
func checkDarwinReleased(t *testing.T, original, result *os.File) {
	t.Helper()
	if result != nil || original == nil || original.Fd() != ^uintptr(0) {
		t.Fatalf("rejected descriptor escaped: original %v, result %v", original, result)
	}
}

func TestDarwinAdmission(t *testing.T) {
	host := t.TempDir()
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := os.WriteFile(host+"/file", []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	p := gofs.MustPath("/file")
	for _, failure := range []error{unix.EIO, context.Canceled, nil} {
		o := gofs.OpenOptions{Read: true, Write: true, Truncate: failure != nil, Append: failure == nil}
		fd, err := darwinStream(dir, "file", o, false, 0)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		blocking := localSetBlocking
		switch failure {
		case unix.EIO:
			blocking = func(*os.File) error { return failure }
		case context.Canceled:
			cancel()
		}
		got, err := darwinVerify(ctx, p, fd, o, blocking)
		cancel()
		if failure != nil {
			expectLocalFailure(t, err, nil, failure, gofs.EffectNone)
			checkDarwinReleased(t, fd, got)
		} else {
			if err != nil || got != fd {
				t.Fatal(got, err)
			}
			checkStreamDescriptor(t, got, unix.O_RDWR|unix.O_APPEND)
			if err := got.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if data, err := os.ReadFile(host + "/file"); err != nil || string(data) != "original" {
			t.Fatal(string(data), err)
		}
	}
}

func TestDarwinReleasedDescriptor(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	p := gofs.MustPath("/a/b")
	for _, err := range []error{
		darwinStorage(dir, gofs.OpenOptions{Coherent: true}),
		darwinStorage(dir, gofs.OpenOptions{Append: true, Write: true}),
		darwinCheckExclusive(dir),
		localModeSupport(dir, gofs.CreateSecurity{Perm: gofs.WithMode(0)}),
		localOwnershipSupport(dir),
	} {
		if !errors.Is(err, unix.EBADF) {
			t.Fatal(err)
		}
	}
	if _, _, err := changeParent(context.Background(), dir, "Open", p); !errors.Is(err, unix.EBADF) {
		t.Fatal(err)
	}
	_, err = darwinWalk(context.Background(), dir, "OpenDir", p, p, true, nil)
	expectLocalFailure(t, err, nil, unix.EBADF, gofs.EffectNone)
	if !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	var fd *os.File
	err = unix.EEXIST
	finishLocal(dir, &fd, &err, "Open", p, gofs.EffectNone)
	expectLocalFailure(t, err, nil, unix.EEXIST, gofs.EffectNone)
	if err == unix.EEXIST || !errors.Is(err, os.ErrClosed) {
		t.Fatal("release failure allowed another insertion", err)
	}
}

func TestDarwinDirectoryMismatch(t *testing.T) {
	p := gofs.MustPath("/parent/file")
	for _, tc := range []struct {
		kind         gofs.Kind
		lookup, code error
	}{
		{gofs.KindFile, nil, gofs.ErrNotDir},
		{gofs.KindOther, nil, gofs.ErrNotDir},
		{gofs.KindSymlink, nil, gofs.ErrSymlink},
		{gofs.KindDirectory, nil, nil},
		{0, unix.ENOENT, nil},
		{0, unix.EACCES, nil},
	} {
		err := darwinDirectoryMismatch("Open", p, gofs.Info{Kind: tc.kind}, tc.lookup)
		expectLocalFailure(t, err, tc.code, unix.ENOTDIR, gofs.EffectNone)
		if tc.lookup != nil && !errors.Is(err, tc.lookup) {
			t.Fatalf("lost second lookup error %v in %v", tc.lookup, err)
		}
	}
}

func TestDarwinInvalidListingName(t *testing.T) {
	checkLocalListingRefusal(t, "bad\xff", gofs.ErrInvalidName, gofs.ErrInvalidName)
}

func TestDarwinDiagnostics(t *testing.T) {
	for _, tc := range []struct{ cause, code error }{
		{unix.ENOENT, gofs.ErrNotExist}, {unix.ENOTDIR, gofs.ErrNotDir},
		{unix.EISDIR, gofs.ErrIsDir}, {unix.ELOOP, gofs.ErrSymlink},
		{unix.EILSEQ, gofs.ErrInvalidName}, {unix.ENAMETOOLONG, gofs.ErrNameTooLong},
		{unix.ENOSYS, gofs.ErrNotSupported}, {unix.EOPNOTSUPP, gofs.ErrNotSupported},
		{unix.EACCES, gofs.ErrPermission}, {unix.EIO, nil}, {unix.EINVAL, nil},
	} {
		err := darwinLookup("Lstat", gofs.Root(), "stat", tc.cause)
		expectLocalFailure(t, err, tc.code, tc.cause, gofs.EffectNone)
	}
	for _, tc := range []struct {
		cause, code error
		effect      gofs.Effect
	}{
		{unix.ENOSYS, gofs.ErrNotSupported, gofs.EffectNone},
		{unix.ENOENT, gofs.ErrNotExist, gofs.EffectNone},
		{unix.EROFS, gofs.ErrPermission, gofs.EffectNone},
		{unix.EIO, nil, gofs.EffectUnknown},
	} {
		err := metadataResult("Chmod", gofs.Root(), tc.cause)
		expectLocalFailure(t, err, tc.code, tc.cause, tc.effect)
	}
}

func FuzzDarwinStat(f *testing.F) {
	// time.Time counts seconds from year 1. The largest Unix timestamps
	// would wrap that internal count and appear to predate the Unix epoch.
	maxTime := int64(math.MaxInt64) + (time.Time{}).Unix()
	for _, kind := range []uint16{unix.S_IFREG, unix.S_IFDIR, unix.S_IFLNK, unix.S_IFSOCK, unix.S_IFIFO, unix.S_IFCHR, unix.S_IFBLK, 0} {
		f.Add(kind|0777, int64(7), int64(-1), int64(0), uint32(42), true)
	}
	for _, sec := range []int64{math.MinInt64, 0, maxTime, maxTime + 1, math.MaxInt64} {
		f.Add(uint16(unix.S_IFREG), int64(math.MaxInt64), sec, int64(999999999), uint32(0), true)
	}
	f.Add(uint16(unix.S_IFREG), int64(-1), int64(0), int64(1e9), ^uint32(0), false)
	f.Fuzz(func(t *testing.T, bits uint16, size, sec, ns int64, uid uint32, mapped bool) {
		st := unix.Stat_t{Mode: bits, Size: size, Uid: uid, Gid: ^uid}
		st.Mtim = unix.Timespec{Sec: sec, Nsec: ns}
		var ids localIDs
		if mapped {
			ids.authority = "host"
		}
		info := darwinInfo(st, &ids)
		regular := bits&unix.S_IFMT == unix.S_IFREG
		if (darwinRegular(info) == nil) != regular || !info.ModeKnown || info.Mode.Perm() != gofs.Mode(bits&0777) ||
			info.SizeKnown != (regular && size >= 0) || info.SizeKnown && info.Size != size ||
			info.ModTimeKnown != (sec <= maxTime && ns >= 0 && ns < 1e9) ||
			info.ModTimeKnown && info.ModTime != time.Unix(sec, ns) {
			t.Fatal(st, info)
		}
		if info.Owner.Set != mapped || info.Group.Set != mapped || mapped &&
			(info.Owner.Value.ID != strconv.FormatUint(uint64(uid), 10) || info.Group.Value.ID != strconv.FormatUint(uint64(^uid), 10)) {
			t.Fatal(info)
		}
	})
}

// A failed parent release after the change must close the selected file.
// In particular, cleanup must never try to remove the old pathname.
func TestDarwinPostEffectFailure(t *testing.T) {
	checkDarwinPostEffect(t, true, "original", "new")
	checkDarwinPostEffect(t, false, "", "new")
}

func FuzzDarwinPostEffectFailure(f *testing.F) {
	f.Add(true, "original", "new")
	f.Add(false, "", "new")
	f.Fuzz(checkDarwinPostEffect)
}

func checkDarwinPostEffect(t *testing.T, truncate bool, original, replacement string) {
	t.Helper()
	original = original[:min(len(original), 4096)]
	replacement = replacement[:min(len(replacement), 4096)]
	host := t.TempDir()
	name := host + "/file"
	if truncate {
		if err := os.WriteFile(name, []byte(original), 0600); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	o := gofs.OpenOptions{Write: true, Create: !truncate, Truncate: truncate}
	p := gofs.MustPath("/file")
	file, effect, err := darwinSelect(context.Background(), dir, p, "file", o)
	if err != nil || effect != gofs.EffectApplied {
		t.Fatal(file, effect, err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name, host+"/old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(replacement), 0600); err != nil {
		t.Fatal(err)
	}
	fd := file
	finishLocal(dir, &file, &err, "Open", p, effect)
	expectLocalFailure(t, err, nil, os.ErrClosed, gofs.EffectApplied)
	checkDarwinReleased(t, fd, file)
	if data, err := os.ReadFile(name); err != nil || string(data) != replacement {
		t.Fatal(string(data), err)
	}
	if st, err := os.Stat(host + "/old"); err != nil || st.Size() != 0 {
		t.Fatal(st, err)
	}
}

func FuzzDarwinInsertFailure(f *testing.F) {
	for _, code := range []unix.Errno{unix.EEXIST, unix.EACCES, unix.EPERM, unix.EROFS, unix.EILSEQ, unix.ENAMETOOLONG, unix.ENOENT, unix.EIO} {
		f.Add(uint16(code))
	}
	f.Fuzz(func(t *testing.T, number uint16) {
		cause := unix.Errno(number)
		effect, err := darwinInsertFailure(gofs.MustPath("/file"), cause)
		if cause == unix.EEXIST {
			if effect != gofs.EffectNone || err != cause {
				t.Fatal(effect, err)
			}
			return
		}
		var code error
		want := gofs.EffectUnknown
		switch cause {
		case unix.EROFS:
			code, want = gofs.ErrPermission, gofs.EffectNone
		case unix.ENAMETOOLONG:
			code, want = gofs.ErrNameTooLong, gofs.EffectNone
		case unix.EILSEQ:
			code, want = gofs.ErrInvalidName, gofs.EffectNone
		case unix.EACCES, unix.EPERM:
			code = gofs.ErrPermission
		}
		expectLocalFailure(t, err, code, cause, want)
		if effect != want || err == cause {
			t.Fatalf("exposed retry signal for %v, effect %v", cause, effect)
		}
	})
}

func TestDarwinDirectoryFallback(t *testing.T) {
	host := t.TempDir()
	if err := os.Mkdir(host+"/dir", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("dir", host+"/link"); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const required = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	for _, tc := range []struct {
		name    string
		read    bool
		failure error
	}{
		{"dir", false, unix.ENOSYS}, {"dir", false, unix.EACCES}, {"dir", false, unix.EIO},
		{"dir", false, unix.EINVAL}, {"link", false, unix.EINVAL}, {"link", true, nil},
	} {
		calls := 0
		open := func(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
			calls++
			if dir != root || name != tc.name || mode != 0 || flags&required != required {
				t.Fatalf("changed directory request %q, flags %#x, mode %o", name, flags, mode)
			}
			if !tc.read && calls == 1 {
				if flags != required|darwinSearch {
					t.Fatalf("search flags %#x", flags)
				}
				return nil, tc.failure
			}
			if flags != required|unix.O_RDONLY {
				t.Fatalf("read flags %#x", flags)
			}
			return darwinOpenat(dir, name, flags, mode)
		}
		fd, err := openDarwinDirectory(root, tc.name, tc.read, open)
		if fd != nil {
			if closeErr := fd.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
		}
		wantCalls := 1
		if tc.failure == unix.EINVAL {
			wantCalls++ // Only a rejected search mode permits a readable retry.
		}
		if calls != wantCalls {
			t.Fatalf("open %q with failure %v: got %d calls, want %d", tc.name, tc.failure, calls, wantCalls)
		}
		switch {
		case tc.failure != nil && tc.failure != unix.EINVAL:
			if fd != nil || err != tc.failure {
				t.Fatalf("lost %v: %v, %v", tc.failure, fd, err)
			}
		case tc.name == "link":
			if fd != nil || err != unix.ELOOP && err != unix.ENOTDIR {
				t.Fatal(fd, err)
			}
		default:
			if err != nil || fd == nil {
				t.Fatal(fd, err)
			}
		}
	}
}

func TestDarwinDirectoryFallbackRequiresSearch(t *testing.T) {
	host := t.TempDir()
	if err := os.Mkdir(host+"/slot", 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var selected *os.File
	open := func(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
		if flags&darwinSearch != 0 {
			return nil, unix.EINVAL
		}
		fd, err := darwinOpenat(dir, name, flags, mode)
		if err != nil {
			t.Fatal(err)
		}
		selected = fd
		t.Cleanup(func() {
			if fd.Fd() != ^uintptr(0) {
				fd.Close()
			}
		})
		// macOS can deny renaming a read-only directory. Revoke search
		// after the move, before the fallback checks the selected directory.
		if err := os.Rename(host+"/slot", host+"/old"); err != nil {
			t.Fatal(err)
		}
		if err := fd.Chmod(0400); err != nil {
			t.Fatal(err)
		}
		if err := unix.Access(host+"/old", unix.X_OK); err == nil {
			t.Skip("credentials can search a read-only directory")
		} else if err != unix.EACCES {
			t.Fatal(err)
		}
		// A second lookup by name would now grant access.
		if err := os.Mkdir(host+"/slot", 0700); err != nil {
			t.Fatal(err)
		}
		return fd, nil
	}
	fd, err := openDarwinDirectory(root, "slot", false, open)
	if err != unix.EACCES {
		t.Fatalf("binding a readable directory without search permission returned %v", err)
	}
	checkDarwinReleased(t, selected, fd)
}

// The native deployment check must distinguish a kernel honoring no-follow
// from a broken adapter that ignores the flag on a known directory link.
func TestDarwinNoFollowControl(t *testing.T) {
	host := t.TempDir()
	if err := os.Symlink(".", host+"/self"); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	rejectsLink := func(open darwinOpenFunc) bool {
		fd, err := openDarwinDirectory(root, "self", false, open)
		if fd != nil {
			if err := fd.Close(); err != nil {
				t.Fatal(err)
			}
			return false
		}
		return err == unix.ELOOP || err == unix.ENOTDIR
	}
	ignoreNoFollow := func(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
		return darwinOpenat(dir, name, flags&^unix.O_NOFOLLOW, mode)
	}
	if !rejectsLink(darwinOpenat) || rejectsLink(ignoreNoFollow) {
		t.Fatal("directory lookup failed to distinguish an ignored no-follow flag")
	}
}

func TestDarwinInspectionFailure(t *testing.T) {
	// A new Go handle over an invalid descriptor fails fstat. No real
	// descriptor can be reassigned to this value during the test.
	fd := os.NewFile(math.MaxInt32, "invalid")
	blocking := func(*os.File) error {
		t.Fatal("attempted flag restoration after failed fstat")
		return nil
	}
	opts := gofs.OpenOptions{Write: true, Truncate: true}
	got, err := darwinVerify(context.Background(), gofs.MustPath("/file"), fd, opts, blocking)
	expectLocalFailure(t, err, nil, unix.EBADF, gofs.EffectNone)
	checkDarwinReleased(t, fd, got)
}

// Only the directory at the other operand's depth matters. A closed
// descriptor exposes an accidental stat at either neighboring step.
func TestDarwinAncestorObservation(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	closed, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := darwinStat(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	a := darwinAncestor{depth: 2}
	if err := a.observe(closed); err != nil || a.known {
		t.Fatal(a, err)
	}
	if err := a.observe(dir); err != nil || !a.matches(st) {
		t.Fatal(a, err)
	}
	if err := a.observe(closed); err != nil || !a.matches(st) {
		t.Fatal(a, err)
	}
	other := st
	other.Dev ^= 1
	if a.matches(other) {
		t.Fatal("equal inode numbers on different devices matched")
	}
	other = st
	other.Ino ^= 1
	if a.matches(other) {
		t.Fatal("different inode numbers matched")
	}
	failed := darwinAncestor{depth: 1}
	if err := failed.observe(closed); err != unix.EBADF || failed.known {
		t.Fatal(failed, err)
	}
}

// A failed release must distinguish a completed move from a successful
// no-op, including when two different names refer to one file.
func TestDarwinRenameRelease(t *testing.T) {
	for _, tc := range []struct {
		dest string
		want gofs.Effect
	}{
		{"source", gofs.EffectNone},
		{"alias", gofs.EffectNone},
		{"moved", gofs.EffectApplied},
	} {
		t.Run(tc.dest, func(t *testing.T) {
			host := t.TempDir()
			if err := os.WriteFile(host+"/source", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(host+"/source", host+"/alias"); err != nil {
				t.Fatal(err)
			}
			parent, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			src, dst := gofs.MustPath("/source"), gofs.MustPath("/"+tc.dest)
			from := renameSlot{parent: parent, name: "source"}
			to := renameSlot{parent: parent, name: tc.dest}
			effect := gofs.EffectNone
			err = renameLocalAt(context.Background(), src, dst, gofs.RenameOptions{Replace: true}, from, to, &effect)
			if err := errors.Join(err, parent.Close()); err != nil {
				t.Fatal(err)
			}
			releaseRename(parent, src, &effect, &err)
			expectLocalFailure(t, err, nil, os.ErrClosed, tc.want)
			entries, err := os.ReadDir(host)
			other := "source"
			if tc.want == gofs.EffectApplied {
				other = "moved"
			}
			if err != nil || len(entries) != 2 || entries[0].Name() != "alias" || entries[1].Name() != other {
				t.Fatal(entries, err)
			}
			for _, entry := range entries {
				data, err := os.ReadFile(host + "/" + entry.Name())
				if err != nil || string(data) != "original" {
					t.Fatal(string(data), err)
				}
			}
		})
	}
}
