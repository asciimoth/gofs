package native_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

func TestLocalOpenPathLimit(t *testing.T) {
	host := t.TempDir()
	v := localView(t, host)
	defer localClose(t, v)

	checkLimit := func(err error) {
		t.Helper()
		requireLocalError(t, err, gofs.ErrNameTooLong)
		if !errors.Is(err, unix.ENAMETOOLONG) {
			t.Fatalf("lost native length error: %v", err)
		}
	}
	long := gofs.MustPath("/" + strings.Repeat("a", unix.PathMax))
	_, err := v.Lstat(ctx, long)
	checkLimit(err)
	d, err := v.OpenDir(ctx, long)
	if d != nil {
		localClose(t, d)
		t.Fatal("OpenDir returned a cursor")
	}
	checkLimit(err)
	for _, bind := range []func() (gofs.FS, error){
		func() (gofs.FS, error) { return v.Sub(ctx, long) },
		func() (gofs.FS, error) { return native.OpenLocal(long.String(), native.LocalOptions{}) },
	} {
		child, err := bind()
		if child != nil {
			localClose(t, child)
			t.Fatal("oversized path returned a view")
		}
		checkLimit(err)
	}

	// The relative operand must fit together with its terminating NUL.
	// A missing parent would mask an oversized operand if selected first.
	const prefix = "missing/"
	for _, size := range []int{unix.PathMax - 1, unix.PathMax, unix.PathMax + 1} {
		p := gofs.MustPath("/" + prefix + strings.Repeat("a", size-len(prefix)))
		for _, opts := range []gofs.OpenOptions{
			{Read: true},
			{Write: true, Create: true},
			{Write: true, Create: true, Exclusive: true},
		} {
			f, err := v.Open(ctx, p, opts)
			if f != nil {
				localClose(t, f)
				t.Fatalf("Open with %d bytes and %+v returned a file", size, opts)
			}
			if size < unix.PathMax {
				requireLocalError(t, err, gofs.ErrNotExist)
				continue
			}
			checkLimit(err)
		}
	}
	if entries, err := os.ReadDir(host); err != nil || len(entries) != 0 {
		t.Fatalf("after refused opens, directory contains %v, %v", entries, err)
	}
}

func TestLocalBoundLifetime(t *testing.T) {
	host := t.TempDir()
	original := host + "/sub"
	if err := os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	name := "raw\xff"
	if err := os.WriteFile(original+"/"+name, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	sub, err := v.Sub(ctx, gofs.MustPath("/sub"))
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, sub)
	p := gofs.MustPath("/" + name)
	a, err := sub.Open(ctx, p, gofs.OpenOptions{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, a)
	d, err := sub.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	localClose(t, v)
	if err = os.Rename(original, host+"/moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(original, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := sub.Sub(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, s)
	info, err := s.Lstat(ctx, p)
	if err != nil || info.Kind != gofs.KindFile || !info.SizeKnown || info.Size != 3 || !info.ModeKnown {
		t.Fatal(info, err)
	}
	moved := host + "/moved/" + name
	native, err := os.Stat(moved)
	if err != nil {
		t.Fatal(err)
	}
	// os.Stat can lose subsecond precision even on a 64-bit target.
	wantTime, known := native.ModTime(), strconv.IntSize == 64
	var sx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, moved, 0, unix.STATX_MTIME, &sx); err == nil {
		known = sx.Mask&unix.STATX_MTIME != 0
		wantTime = time.Unix(sx.Mtime.Sec, int64(sx.Mtime.Nsec))
	}
	if info.ModTimeKnown != known {
		t.Fatalf("ModTimeKnown = %t, want %t", info.ModTimeKnown, known)
	}
	if info.Mode != native.Mode() || (known && !info.ModTime.Equal(wantTime)) {
		t.Fatalf("Lstat returned mode %v and time %v, want %v and %v", info.Mode, info.ModTime, native.Mode(), wantTime)
	}
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	ns, nsErr := os.Readlink("/proc/self/ns/user")
	var owner, group gofs.OptionalPrincipal
	if bootErr == nil && nsErr == nil && strings.TrimSpace(string(boot)) != "" {
		authority := "linux:" + strings.TrimSpace(string(boot)) + "/" + ns
		st := native.Sys().(*syscall.Stat_t)
		owner = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: authority, Scheme: "unix-uid", ID: fmt.Sprint(st.Uid)}}
		group = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: authority, Scheme: "unix-gid", ID: fmt.Sprint(st.Gid)}}
	}
	if info.Owner != owner || info.Group != group {
		t.Fatalf("Lstat returned owner %v and group %v, want %v and %v", info.Owner, info.Group, owner, group)
	}
	batch, err := d.ReadDir(ctx, math.MaxInt)
	if err != nil || len(batch) != 1 || batch[0].Name.String() != name || batch[0].Info != info {
		t.Fatal(batch, err)
	}
	for range 2 {
		entries, err := d.ReadDir(ctx, 1)
		if entries != nil || err != io.EOF {
			t.Fatal(entries, err)
		}
	}
	b, err := s.Open(ctx, p, gofs.OpenOptions{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, b)
	if err = os.Remove(host + "/moved/" + name); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(host+"/moved/"+name, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, h := range []gofs.File{a, b} {
		data, err := io.ReadAll(h)
		if err != nil || string(data) != "abc" {
			t.Fatal(string(data), err)
		}
	}
}

func TestLocalDirectoryChildPermission(t *testing.T) {
	host := t.TempDir()
	dir := host + "/reports"
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/file.txt", nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0400); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if _, err := os.Lstat(dir + "/file.txt"); err == nil {
		t.Skip("current credentials can still search this directory")
	} else if !errors.Is(err, syscall.EACCES) {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	path := gofs.MustPath("/reports")
	d, err := v.OpenDir(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	entries, err := d.ReadDir(ctx, 0)
	requireLocalError(t, err, gofs.ErrPermission)
	var op *gofs.OpError
	if len(entries) != 0 || !errors.As(err, &op) || op.Path != path ||
		op.Component != gofs.MustPath("/reports/file.txt") || !errors.Is(err, syscall.EACCES) ||
		strings.Count(err.Error(), gofs.ErrPermission.Error()) != 1 {
		t.Fatalf("child inspection = %v, %v", entries, err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if b, again := d.ReadDir(ctx, 1); len(b) != 0 || again != err {
		t.Fatalf("terminal failure changed: %v, %v", b, again)
	}
	fresh, err := v.OpenDir(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, fresh)
	if b, err := fresh.ReadDir(ctx, 0); len(b) != 1 || b[0].Name.String() != "file.txt" || err != nil {
		t.Fatalf("fresh cursor = %v, %v", b, err)
	}
}

func TestLocalNestedCreate(t *testing.T) {
	checkLocalNestedCreate(t, t.TempDir())
}

func checkLocalNestedCreate(t *testing.T, host string) {
	t.Helper()
	if err := os.MkdirAll(host+"/reports/daily", 0700); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	for _, tc := range []struct {
		name      string
		exclusive bool
	}{
		{"/reports/file.txt", false},
		{"/reports/daily/file.txt", true},
	} {
		p := gofs.MustPath(tc.name)
		opts := gofs.OpenOptions{
			Write: true, Create: true, Exclusive: tc.exclusive,
			Security: gofs.CreateSecurity{Access: gofs.OwnerOnly},
		}
		f, err := v.Open(ctx, p, opts)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write([]byte("report"))
		localClose(t, f)
		if err != nil {
			t.Fatal(err)
		}
		opts.Exclusive = true
		f, err = v.Open(ctx, p, opts)
		if f != nil {
			t.Fatal("exclusive collision returned a file")
		}
		requireLocalError(t, err, gofs.ErrExist)
		if data, err := os.ReadFile(host + tc.name); err != nil || string(data) != "report" {
			t.Fatalf("%s contains %q, %v", tc.name, data, err)
		}
		if st, err := os.Stat(host + tc.name); err != nil || st.Mode().Perm()&^0600 != 0 {
			t.Fatalf("%s metadata = %v, %v", tc.name, st, err)
		}
	}
}

func localProfile() gofs.ConformanceProfile {
	profile := testfs.FullProfile
	profile.LinkChmod = false
	profile.Chown = true
	return profile
}

// Run through the public entry points with arbitrary raw components, modes,
// payloads and directory batch sizes. Each iteration owns its host fixture.
func FuzzLocalStreams(f *testing.F) {
	f.Add("ordinary", []byte("abc"), uint16(0600), true, uint8(1), int64(1)<<31, uint32(1))
	f.Add("\xff", []byte{}, uint16(0), false, uint8(255), int64(-1), uint32(999999999))
	f.Add("..", []byte("x"), uint16(0777), false, uint8(0), int64(0), uint32(0))
	f.Fuzz(func(t *testing.T, name string, data []byte, mode uint16, private bool, batch uint8, seconds int64, nsec uint32) {
		n, err := gofs.ParseName(name)
		if err != nil || len(name) > 255 || len(data) > 65536 {
			return
		}
		host := t.TempDir()
		v := localView(t, host)
		defer localClose(t, v)
		p, err := gofs.Root().Child(n)
		if err != nil {
			t.Fatal(err)
		}
		sec := gofs.CreateSecurity{Perm: gofs.WithMode(gofs.Mode(mode & 0777))}
		if private {
			sec.Access = gofs.OwnerOnly
			sec.Perm.Value &= 0700
		}
		o := gofs.OpenOptions{Write: true, Create: true, Exclusive: true, Security: sec}
		h, err := v.Open(ctx, p, o)
		if err != nil {
			t.Fatal(err)
		}
		testfs.WriteBytes(t, h, data)
		if n, err := h.Read(nil); n != 0 || err != gofs.ErrPermission {
			t.Fatal(n, err)
		}
		localClose(t, h)
		for _, op := range []func([]byte) (int, error){h.Read, h.Write} {
			if n, err := op(nil); n != 0 || err != gofs.ErrClosed {
				t.Fatal(n, err)
			}
		}
		requireLocalError(t, h.Close(), gofs.ErrClosed)
		_, err = v.Open(ctx, p, o)
		requireLocalError(t, err, gofs.ErrExist)
		// Keep Unix nanoseconds representable when setting the fixture time.
		// The filesystem can clamp or round it, so sample the stored instant.
		mt := time.Unix(seconds%(1<<33), int64(nsec%1e9))
		setLocalModTime(t, host+"/"+name, mt)
		var st unix.Statx_t
		statErr := unix.Statx(unix.AT_FDCWD, host+"/"+name, 0, unix.STATX_MTIME, &st)
		info, err := v.Lstat(ctx, p)
		if err != nil || !info.SizeKnown || info.Mode.Perm()&^sec.Perm.Value != 0 || info.Size != int64(len(data)) {
			t.Fatal(info, err)
		}
		if statErr == nil && st.Mask&unix.STATX_MTIME != 0 {
			if !info.ModTimeKnown || info.ModTime.Unix() != st.Mtime.Sec || info.ModTime.Nanosecond() != int(st.Mtime.Nsec) {
				t.Fatalf("Lstat time = %v, want statx seconds %d and nanoseconds %d", info.ModTime, st.Mtime.Sec, st.Mtime.Nsec)
			}
		}
		d, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		defer localClose(t, d)
		entries, err := d.ReadDir(ctx, int(batch)+1)
		if err != nil || len(entries) != 1 || entries[0].Name != n || entries[0].Info != info {
			t.Fatal(entries, err)
		}
		if err = os.Chmod(host+"/"+name, 0600); err != nil {
			t.Fatal(err)
		}
		reader, err := v.Open(ctx, p, gofs.OpenOptions{Read: true, RegularOnly: true, Coherent: true})
		if err != nil {
			t.Fatal(err)
		}
		defer localClose(t, reader)
		if n, err := reader.Write(nil); n != 0 || err != gofs.ErrPermission {
			t.Fatal(n, err)
		}
		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatal(got, err)
		}
		app, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Append: true, Coherent: true})
		if err != nil {
			t.Fatal(err)
		}
		testfs.WriteBytes(t, app, []byte("x"))
		localClose(t, app)
		got, err = io.ReadAll(reader)
		if err != nil || string(got) != "x" {
			t.Fatal(got, err)
		}
		o = gofs.OpenOptions{Read: true, Write: true, Create: true, Truncate: true, Security: gofs.CreateSecurity{Owner: gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id", ID: "7"}}}}
		h, err = v.Open(ctx, p, o)
		if err != nil {
			t.Fatal(err)
		}
		localClose(t, h)
		info, err = v.Lstat(ctx, p)
		if err != nil || info.Size != 0 || info.Mode.Perm() != 0600 {
			t.Fatal(info, err)
		}
	})
}

func TestLocalCreationPolicy(t *testing.T) {
	host := t.TempDir()
	if err := os.Mkdir(host+"/sub", 0700); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	child, err := v.Sub(ctx, gofs.MustPath("/sub"))
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, child)
	if err = os.Rename(host+"/sub", host+"/moved"); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(host+"/sub", 0700); err != nil {
		t.Fatal(err)
	}
	o := gofs.OpenOptions{Write: true, Create: true, Security: gofs.CreateSecurity{Access: gofs.OwnerOnly}}
	f, err := child.Open(ctx, testfs.FilePath, o)
	if err != nil {
		t.Fatal(err)
	}
	localClose(t, f)
	i, err := os.Stat(host + "/moved/file")
	if err != nil || i.Mode().Perm()&^0600 != 0 {
		t.Fatal(i, err)
	}
	if _, err = os.Stat(host + "/sub/file"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	o.Security.Group = gofs.WithPrincipal(gofs.PrincipalID{Authority: "unmapped", Scheme: "unix-gid", ID: "3"})
	for _, exclusive := range []bool{false, true} {
		o.Exclusive = exclusive
		f, err = child.Open(ctx, gofs.MustPath("/uncreated"), o)
		if f != nil {
			t.Fatal(f)
		}
		requireLocalError(t, err, gofs.ErrNotSupported)
	}
	if _, err = os.Stat(host + "/moved/uncreated"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	_, err = child.Open(ctx, testfs.FilePath, o)
	requireLocalError(t, err, gofs.ErrExist)
	_, err = child.Open(nil, testfs.FilePath, o)
	requireLocalError(t, err, gofs.ErrInvalidOptions)
}

func TestLocalInheritedACL(t *testing.T) {
	tool, err := exec.LookPath("setfacl")
	if err != nil {
		t.Skip("setfacl unavailable")
	}
	host := t.TempDir()
	// Grant a named non-owner full permissions in the parent default ACL.
	// POSIX ACLs constrain that entry by the group-class mask of the child.
	if out, err := exec.Command(tool, "-d", "-m", "u:65534:rwx", host).CombinedOutput(); err != nil {
		t.Skipf("default ACL unavailable: %s", out)
	}
	v := localView(t, host)
	defer localClose(t, v)
	for _, tc := range []struct {
		name string
		sec  gofs.CreateSecurity
		mode os.FileMode
	}{
		{"default", gofs.CreateSecurity{}, 0666},
		{"private", gofs.CreateSecurity{Access: gofs.OwnerOnly}, 0600},
		{"zero", gofs.CreateSecurity{Perm: gofs.WithMode(0)}, 0},
	} {
		// Compare with the native creation rule under this same ACL and umask.
		ref, err := os.OpenFile(host+"/reference-"+tc.name, os.O_CREATE|os.O_EXCL|os.O_RDWR, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		st, err := ref.Stat()
		localClose(t, ref)
		if err != nil {
			t.Fatal(err)
		}
		p := gofs.MustPath("/" + tc.name)
		h, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Create: true, Exclusive: true, Security: tc.sec})
		if err != nil {
			t.Fatal(err)
		}
		localClose(t, h)
		i, err := v.Lstat(ctx, p)
		if err != nil || !i.ModeKnown || i.Mode.Perm() != st.Mode().Perm() || i.Mode.Perm()&^tc.mode != 0 {
			t.Fatal(i, st.Mode(), err)
		}
	}
}

func TestLocalSetgidParent(t *testing.T) {
	host := t.TempDir()
	if err := os.Chmod(host, os.ModeSetgid|0700); errors.Is(err, os.ErrPermission) {
		t.Skipf("setgid directory fixture unavailable: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(host)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&os.ModeSetgid == 0 {
		t.Skip("filesystem cleared the fixture's setgid bit")
	}
	v := localView(t, host)
	defer localClose(t, v)
	parent, err := v.Lstat(ctx, gofs.Root())
	if err != nil || !parent.ModeKnown || parent.Mode&os.ModeSetgid == 0 {
		t.Fatal(parent, err)
	}
	h, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Create: true, Exclusive: true, Write: true})
	if err != nil {
		t.Fatal(err)
	}
	localClose(t, h)
	child, err := v.Lstat(ctx, testfs.FilePath)
	if err != nil || child.Group != parent.Group {
		t.Fatalf("child group %v, %v; want parent group %v", child.Group, err, parent.Group)
	}
}

func TestLocalProcMagicLink(t *testing.T) {
	host := t.TempDir()
	file, err := os.Create(host + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, file)
	if _, err = file.WriteString("original"); err != nil {
		t.Fatal(err)
	}
	dir := fmt.Sprintf("/proc/%d/fd", os.Getpid())
	if _, err = os.Stat(dir); err != nil {
		t.Skipf("procfs fd directory unavailable: %v", err)
	}
	v := localView(t, dir)
	defer localClose(t, v)
	p := gofs.MustPath(fmt.Sprintf("/%d", file.Fd()))
	info, err := v.Lstat(ctx, p)
	if err != nil || info.Kind != gofs.KindSymlink {
		t.Fatal(info, err)
	}
	h, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Truncate: true})
	if h != nil {
		t.Fatal(h)
	}
	requireLocalError(t, err, gofs.ErrSymlink)
	if data, err := os.ReadFile(host + "/file"); err != nil || string(data) != "original" {
		t.Fatal(string(data), err)
	}
}

// The 32-bit utimensat ABI cannot set timestamps beyond its signed range.
func setLocalModTime(t *testing.T, path string, mt time.Time) {
	t.Helper()
	if strconv.IntSize == 32 && (mt.Unix() < math.MinInt32 || mt.Unix() > math.MaxInt32) {
		touch, err := exec.LookPath("touch")
		if err != nil {
			t.Skip("touch unavailable for time64 fixture")
		}
		if out, err := exec.Command(touch, "-d", mt.UTC().Format(time.RFC3339Nano), path).CombinedOutput(); err != nil {
			t.Skipf("time64 fixture unavailable: %v: %s", err, out)
		}
		return
	}
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPost2038ModTime(t *testing.T) {
	host := t.TempDir()
	if err := os.WriteFile(host+"/file", nil, 0600); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	for _, want := range []time.Time{
		time.Unix(-1, 123456789),
		time.Unix(math.MaxInt32, 999999999),
		time.Unix(1<<31, 1),
		time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC),
		time.Unix(1<<32, 987654321),
	} {
		stamp := want.UTC().Format(time.RFC3339Nano)
		t.Run(stamp, func(t *testing.T) {
			setLocalModTime(t, host+"/file", want)
			// Compare against the stored value only on filesystems that can
			// represent this particular instant and precision.
			var st unix.Statx_t
			err := unix.Statx(unix.AT_FDCWD, host+"/file", 0, unix.STATX_MTIME, &st)
			if err != nil || st.Mask&unix.STATX_MTIME == 0 || st.Mtime.Sec != want.Unix() || int(st.Mtime.Nsec) != want.Nanosecond() {
				t.Skipf("fixture time unavailable: %+v, %v", st.Mtime, err)
			}
			info, err := v.Lstat(ctx, gofs.MustPath("/file"))
			if err != nil || !info.ModTimeKnown || !info.ModTime.Equal(want) {
				t.Fatalf("Lstat time = %v, err = %v, want %v", info.ModTime, err, want)
			}
			d, err := v.OpenDir(ctx, gofs.Root())
			if err != nil {
				t.Fatal(err)
			}
			defer localClose(t, d)
			entries, err := d.ReadDir(ctx, 1)
			if err != nil || len(entries) != 1 || entries[0].Info != info {
				t.Fatalf("ReadDir = %v, %v, want metadata %v", entries, err, info)
			}
			// A statx reader can observe timestamps beyond the setter's
			// native range. A refused update must preserve the previous time.
			base := time.Unix(1234567890, 0)
			testfs.CheckMutation(t, v.SetModTime(ctx, testfs.FilePath, base), nil)
			expected := want
			var refusal error
			if _, err := unix.TimeToTimespec(want); err != nil {
				expected, refusal = base, gofs.ErrNotSupported
			}
			testfs.CheckMutation(t, v.SetModTime(ctx, testfs.FilePath, want), refusal)
			updated, err := v.Lstat(ctx, testfs.FilePath)
			if err != nil || !updated.ModTimeKnown || !updated.ModTime.Equal(expected) {
				t.Fatalf("after SetModTime: %v, %v, want %v", updated.ModTime, err, expected)
			}
		})
	}
}

func TestLocalLargeFileSize(t *testing.T) {
	host := t.TempDir()
	f, err := os.Create(host + "/sparse")
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, f)
	// The hole crosses both signed and unsigned 32-bit boundaries.
	const size int64 = 1<<32 + 7
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	if limit.Cur < uint64(size+1) {
		t.Skip("file size limit too small for sparse fixture")
	}
	if err := f.Truncate(size); err != nil {
		if errors.Is(err, syscall.EFBIG) {
			t.Skipf("filesystem size limit: %v", err)
		}
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	p := gofs.MustPath("/sparse")
	info, err := v.Lstat(ctx, p)
	if err != nil || !info.SizeKnown || info.Size != size {
		t.Fatalf("Lstat size = %v, %v; want %d", info, err, size)
	}
	writer, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Append: true})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, writer)
	for _, length := range []int64{1<<32 - 1, size} {
		testfs.CheckMutation(t, writer.Truncate(ctx, length), nil)
		if got, err := writer.Size(ctx); err != nil || got != length {
			t.Fatalf("Size after Truncate(%d) = %d, %v", length, got, err)
		}
		if st, err := f.Stat(); err != nil || st.Size() != length {
			t.Fatalf("host stat after Truncate(%d) = %v, %v", length, st, err)
		}
	}
	n, err := writer.Write([]byte{'!'})
	if n != 1 || err != nil {
		t.Fatalf("append = %d, %v", n, err)
	}
	var last [1]byte
	if n, err := f.ReadAt(last[:], size); n != 1 || err != nil || last[0] != '!' {
		t.Fatalf("read at %d = %q, %d, %v", size, last, n, err)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	entries, err := d.ReadDir(ctx, 1)
	if err != nil || len(entries) != 1 || !entries[0].Info.SizeKnown || entries[0].Info.Size != size+1 {
		t.Fatalf("ReadDir = %v, %v; want size %d", entries, err, size+1)
	}
}

func TestLocalDeniedTruncate(t *testing.T) {
	host := t.TempDir()
	name := filepath.Join(host, "file")
	if err := os.WriteFile(name, []byte("keep"), 0400); err != nil {
		t.Fatal(err)
	}
	// A privileged test runner can bypass the file's mode. Check the
	// fixture with a non-truncating open before expecting a denial.
	if f, err := os.OpenFile(name, os.O_WRONLY, 0); err == nil {
		localClose(t, f)
		t.Skip("current credentials can write to a read-only file")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}

	v := localView(t, host)
	defer localClose(t, v)
	for _, opts := range []gofs.OpenOptions{
		{Write: true, Truncate: true},
		{Read: true, Write: true, Truncate: true, Create: true,
			Security: gofs.CreateSecurity{Perm: gofs.WithMode(0600)}},
	} {
		f, err := v.Open(ctx, testfs.FilePath, opts)
		if f != nil {
			localClose(t, f)
			t.Fatalf("Open(%+v) returned a handle", opts)
		}
		requireLocalError(t, err, gofs.ErrPermission)
		if data, err := os.ReadFile(name); err != nil || string(data) != "keep" {
			t.Fatalf("after denied truncate, contents = %q, %v", data, err)
		}
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0400 {
			t.Fatalf("after denied truncate, metadata = %v, %v", info, err)
		}
	}
}

func TestLocalHostPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(absoluteTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "marker")
	if err := os.WriteFile(marker, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	cwd, err := syscall.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// A logical PWD can name the same directory through a symlink.
	// The full local view cannot traverse that spelling.
	alias := filepath.Join(dir, "alias")
	if err := os.Symlink(cwd, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PWD", alias)
	if p, err := native.FromHostPath("."); err != nil || p.String() != cwd {
		t.Fatalf("working directory = %q, %v, want %q", p, err, cwd)
	}
	relative, err := filepath.Rel(cwd, marker)
	if err != nil {
		t.Fatal(err)
	}

	// Conversion removes marker/.. before lookup, so the backend never
	// tries to enter the regular file as a directory. The final slash
	// is also discarded before Lstat.
	p, err := native.FromHostPath(relative + "/../marker/")
	if err != nil || p.String() != marker {
		t.Fatalf("FromHostPath = %q, %v, want %q", p, err, marker)
	}
	view := localView(t, "")
	defer localClose(t, view)
	info, err := view.Lstat(ctx, p)
	if err != nil || !info.IsRegular() {
		t.Fatalf("Lstat(%q) = %v, %v", p, info, err)
	}

	// An explicit symlink survives conversion. The view refuses to
	// traverse it even though its target is the working directory.
	throughLink, err := native.FromHostPath(alias + "/child")
	if err != nil || throughLink.String() != alias+"/child" {
		t.Fatalf("path through alias = %q, %v", throughLink, err)
	}
	_, err = view.Lstat(ctx, throughLink)
	requireLocalError(t, err, gofs.ErrSymlink)
}

func TestHostPathRemovedWorkingDirectory(t *testing.T) {
	dir := absoluteTempDir(t)
	cwd, err := syscall.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(cwd); err != nil {
			t.Fatal(err)
		}
	}()
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}

	// Distinguish a failed getwd from a lookup of the requested file.
	p, err := native.FromHostPath("file")
	var call *os.SyscallError
	if p.IsValid() || !errors.Is(err, os.ErrNotExist) || !errors.As(err, &call) || call.Syscall != "getwd" {
		t.Fatalf("relative path from removed directory = %q, %v", p, err)
	}
	if p, err := native.FromHostPath(dir); err != nil || p.String() != dir {
		t.Fatalf("absolute path to removed directory = %q, %v", p, err)
	}
}

func TestXDGConfigFileType(t *testing.T) {
	dir := absoluteTempDir(t)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_DESKTOP_DIR", "")
	config := filepath.Join(dir, "user-dirs.dirs")
	target := filepath.Join(dir, "settings")
	if err := os.Symlink(target, config); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(target, 0600); err != nil {
		t.Fatal(err)
	}

	// Release a blocked open if the lookup ever starts waiting for a writer.
	timer := time.AfterFunc(5*time.Second, func() {
		if peer, err := os.OpenFile(target, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			peer.Close()
		}
	})
	p, err := native.UserDesktopDir()
	if !timer.Stop() {
		t.Fatal("UserDesktopDir blocked on a FIFO")
	}
	var pathErr *os.PathError
	if p.IsValid() || !errors.As(err, &pathErr) || pathErr.Path != config {
		t.Fatalf("FIFO config = %q, %v", p, err)
	}

	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`XDG_DESKTOP_DIR="/custom"`), 0600); err != nil {
		t.Fatal(err)
	}
	if p, err := native.UserDesktopDir(); err != nil || p.String() != "/custom" {
		t.Fatalf("symlink to regular config = %q, %v", p, err)
	}
}
