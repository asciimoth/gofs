package native_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

func localView(t *testing.T, dir string) gofs.FS {
	t.Helper()
	v, err := native.OpenLocal(dir, native.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func localClose(t *testing.T, h io.Closer) {
	t.Helper()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireLocalError(t *testing.T, err, want error) {
	t.Helper()
	code, effect := gofs.Classify(err)
	if !errors.Is(err, want) || code != want || effect != gofs.EffectNone {
		t.Fatalf("got %v (%v, %v), want %v without effects", err, code, effect, want)
	}
}

func TestLocalLookupDiagnostics(t *testing.T) {
	v := localView(t, t.TempDir())
	defer localClose(t, v)
	testfs.CheckCanceledLookup(t, v)
	_, err := v.Lstat(ctx, gofs.MustPath("/missing"))
	requireLocalError(t, err, gofs.ErrNotExist)
	testfs.CheckDiagnosticJSON(t, err, map[string]any{
		"Op": "Lstat", "Stage": "lookup", "Path": "/missing", "Effect": float64(gofs.EffectNone),
		"Code": gofs.ErrNotExist.Error(), "Err": syscall.ENOENT.Error(),
	})
}

func TestLocalLiteral(t *testing.T) {
	host := t.TempDir()
	dir := filepath.Join(host, "d")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"link": "d", "dangling": "missing"} {
		if err := os.Symlink(target, filepath.Join(host, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		path string
		want error
	}{
		{".", gofs.ErrInvalidPath},
		{"//", gofs.ErrInvalidPath},
		{host + "//", gofs.ErrInvalidPath},
		{host + "/./", gofs.ErrInvalidPath},
		{host + "/link/", gofs.ErrSymlink},
		{dir + "/file/", gofs.ErrNotDir},
		{host + "/.", gofs.ErrInvalidPath},
		{host + "/link", gofs.ErrSymlink},
		{host + "/link/file", gofs.ErrSymlink},
		{dir + "/file", gofs.ErrNotDir},
		{host + "/missing", gofs.ErrNotExist},
	} {
		v, err := native.OpenLocal(test.path, native.LocalOptions{})
		if v != nil {
			t.Fatalf("unexpected view on %q", test.path)
		}
		requireLocalError(t, err, test.want)
	}
	trailing := localView(t, dir+"/")
	if info, err := trailing.Lstat(ctx, gofs.MustPath("/file")); err != nil || info.Kind != gofs.KindFile {
		t.Fatal(info, err)
	}
	localClose(t, trailing)
	for _, root := range []string{"", "/"} {
		base := localView(t, root)
		info, err := base.Lstat(ctx, gofs.MustPath(filepath.Join(dir, "file")))
		localClose(t, base)
		if err != nil || info.Kind != gofs.KindFile {
			t.Fatalf("lookup from root %q = (%v, %v), want a regular file", root, info, err)
		}
	}
	v := localView(t, host)
	defer localClose(t, v)
	read := gofs.OpenOptions{Read: true, RegularOnly: true}
	create := gofs.OpenOptions{Write: true, Create: true, Exclusive: true}
	openOrCreate := gofs.OpenOptions{Write: true, Create: true}
	for _, test := range []struct {
		path string
		opts gofs.OpenOptions
		want error
	}{
		{"/", read, gofs.ErrIsDir},
		{"/", create, gofs.ErrExist},
		{"/d", read, gofs.ErrIsDir},
		{"/link", read, gofs.ErrSymlink},
		{"/link/file", read, gofs.ErrSymlink},
		{"/dangling", create, gofs.ErrExist},
		{"/d/file", create, gofs.ErrExist},
		{"/link/new", create, gofs.ErrSymlink},
		{"/link/new", openOrCreate, gofs.ErrSymlink},
		{"/missing/new", create, gofs.ErrNotExist},
		{"/missing/new", openOrCreate, gofs.ErrNotExist},
		{"/d/file/new", create, gofs.ErrNotDir},
		{"/d/file/new", openOrCreate, gofs.ErrNotDir},
		{"/link/file", gofs.OpenOptions{Write: true, Truncate: true}, gofs.ErrSymlink},
	} {
		f, err := v.Open(ctx, gofs.MustPath(test.path), test.opts)
		if f != nil {
			t.Fatalf("unexpected file on %q", test.path)
		}
		requireLocalError(t, err, test.want)
	}
	for _, test := range []struct {
		path string
		want error
	}{{"/link", gofs.ErrSymlink},
		{"/d/file", gofs.ErrNotDir},
		{"/absent", gofs.ErrNotExist}} {
		p := gofs.MustPath(test.path)
		d, err := v.OpenDir(ctx, p)
		if d != nil {
			t.Fatal(d)
		}
		requireLocalError(t, err, test.want)
		s, err := v.Sub(ctx, p)
		if s != nil {
			t.Fatal(s)
		}
		requireLocalError(t, err, test.want)
	}
	if data, err := os.ReadFile(dir + "/file"); err != nil || string(data) != "original" {
		t.Fatalf("target changed %q %v", data, err)
	}
	if _, err := os.Lstat(dir + "/new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestLocalFIFOAdmission(t *testing.T) {
	host := t.TempDir()
	if err := syscall.Mkfifo(host+"/fifo", 0600); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	p := gofs.MustPath("/fifo")
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for _, opts := range []gofs.OpenOptions{
		{},
		{Read: true, RegularOnly: true},
		{Write: true, Coherent: true},
		{Write: true, Create: true, Truncate: true},
	} {
		// An ordinary FIFO open would wait for a peer. Cancellation alone
		// cannot interrupt that syscall, so bound the wait independently.
		done := make(chan error, 1)
		go func() {
			f, err := v.Open(ctx, p, opts)
			if f != nil {
				f.Close()
				err = errors.New("unexpected FIFO handle")
			}
			done <- err
		}()
		select {
		case err := <-done:
			requireLocalError(t, err, gofs.ErrNotSupported)
		case <-deadline.C:
			// Let a blocked reader or writer finish before fixture cleanup.
			if peer, err := os.OpenFile(host+"/fifo", os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
				defer peer.Close()
			}
			t.Fatalf("Open(%+v) blocked on a FIFO", opts)
		}
	}
	info, err := os.Lstat(host + "/fifo")
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("FIFO after refused opens = %v, %v", info, err)
	}
}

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

func TestLocalValidationAndCursor(t *testing.T) {
	host := t.TempDir()
	for _, name := range []string{"one", "two", "three"} {
		if err := os.Symlink("missing", host+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	v := localView(t, host)
	_, err := v.Open(ctx, gofs.Path{}, gofs.OpenOptions{})
	requireLocalError(t, err, gofs.ErrInvalidPath)
	var typedNil *testfs.PointerContext
	for _, invalid := range []context.Context{nil, typedNil} {
		_, err = v.Lstat(invalid, gofs.Root())
		requireLocalError(t, err, gofs.ErrInvalidOptions)
	}
	_, err = v.Sub(ctx, gofs.Path{})
	requireLocalError(t, err, gofs.ErrInvalidPath)
	c, cancel := context.WithCancelCause(ctx)
	cause := errors.New("stop")
	cancel(cause)
	_, err = v.Lstat(c, gofs.Root())
	if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	ds := make([]gofs.Dir, 2)
	for i := range ds {
		ds[i], err = v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
	}
	localClose(t, v)
	requireLocalError(t, v.Close(), gofs.ErrClosed)
	_, err = v.Sub(c, gofs.Root())
	requireLocalError(t, err, gofs.ErrClosed)
	for i, d := range ds {
		for _, invalid := range []context.Context{nil, typedNil} {
			_, err = d.ReadDir(invalid, 1)
			requireLocalError(t, err, gofs.ErrInvalidOptions)
		}
		_, err = d.ReadDir(nil, -1)
		requireLocalError(t, err, gofs.ErrInvalidOptions)
		if batch, err := d.ReadDir(c, 3); len(batch) != 0 || !errors.Is(err, cause) {
			t.Fatal(batch, err)
		}
		seen := map[gofs.Name]bool{}
		for range 3 {
			batch, err := d.ReadDir(ctx, 1)
			if err != nil || len(batch) != 1 || seen[batch[0].Name] || batch[0].Info.Kind != gofs.KindSymlink {
				t.Fatal(batch, err)
			}
			seen[batch[0].Name] = true
		}
		if i == 0 {
			if batch, err := d.ReadDir(c, 1); len(batch) != 0 || !errors.Is(err, cause) {
				t.Fatal(batch, err)
			}
		}
		for _, readCtx := range []context.Context{ctx, c} {
			if batch, err := d.ReadDir(readCtx, 1); len(batch) != 0 || err != io.EOF {
				t.Fatal(batch, err)
			}
		}
		localClose(t, d)
		requireLocalError(t, d.Close(), gofs.ErrClosed)
		_, err = d.ReadDir(ctx, 1)
		requireLocalError(t, err, gofs.ErrClosed)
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

func TestLocalLargeDirectoryBatches(t *testing.T) {
	host := t.TempDir()
	const count = 257
	remaining := make(map[string]bool, count)
	for i := range count {
		name := strconv.Itoa(i)
		if err := os.WriteFile(filepath.Join(host, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
		remaining[name] = true
	}
	v := localView(t, host)
	defer localClose(t, v)
	// All children were created with the same credentials. Check that
	// every batch reports the same principals as an independent lookup.
	want, err := v.Lstat(ctx, gofs.MustPath("/0"))
	if err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int{0, -1, math.MinInt} {
		cursor, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		first, err := cursor.ReadDir(ctx, 1)
		if err != nil || len(first) != 1 {
			t.Fatal(first, err)
		}
		rest, err := cursor.ReadDir(ctx, limit)
		if err != nil || len(rest) != count-1 {
			t.Fatalf("ReadDir(%d) returned %d, %v", limit, len(rest), err)
		}
		if b, err := cursor.ReadDir(ctx, 1); len(b) != 0 || err != io.EOF {
			t.Fatal(b, err)
		}
		if b, err := cursor.ReadDir(ctx, limit); b == nil || len(b) != 0 || err != nil {
			t.Fatal(b, err)
		}
		localClose(t, cursor)
		seen := map[string]bool{}
		for _, e := range append(first, rest...) {
			if e.Info.Owner != want.Owner || e.Info.Group != want.Group {
				t.Fatalf("ReadDir(%d) principals for %q disagree with Lstat: %+v, %+v", limit, e.Name, e.Info, want)
			}
			if name := e.Name.String(); seen[name] || !remaining[name] {
				t.Fatalf("unexpected or repeated child %q", name)
			} else {
				seen[name] = true
			}
		}
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	for {
		batch, err := d.ReadDir(ctx, math.MaxInt)
		if err == io.EOF && len(batch) == 0 {
			break
		}
		if err != nil || len(batch) == 0 || len(batch) == count {
			t.Fatalf("ReadDir returned %d of %d entries, err = %v", len(batch), count, err)
		}
		for _, entry := range batch {
			name := entry.Name.String()
			if !remaining[name] {
				t.Fatalf("unexpected or repeated child %q", name)
			}
			delete(remaining, name)
		}
	}
	if len(remaining) != 0 {
		t.Fatalf("ReadDir missed %d children", len(remaining))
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

func TestLocalConformance(t *testing.T) {
	checkLocalConformance(t, t.TempDir())
}

func localProfile() gofs.ConformanceProfile {
	profile := testfs.FullProfile
	profile.LinkChmod = false
	profile.Chown = true
	return profile
}

func checkLocalConformance(t *testing.T, host string) {
	t.Helper()
	gofs.RunConformance(t, localProfile(), func(t *testing.T) gofs.FS {
		dir, err := os.MkdirTemp(host, "fixture-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		seedLocalFixture(t, dir)
		return localView(t, dir)
	})
}

func seedLocalFixture(t *testing.T, dir string) {
	t.Helper()
	for _, name := range []string{"dir", "empty"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range map[string]string{"file": "abcde", "dir/inner": "inside"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"link": "dir", "dangling": "missing"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalIndependentAppenders(t *testing.T) {
	checkLocalIndependentAppenders(t, t.TempDir())
}

func checkLocalIndependentAppenders(t *testing.T, host string) {
	t.Helper()
	v := localView(t, host)
	defer localClose(t, v)
	opts := gofs.OpenOptions{Write: true, Append: true, Create: true, Coherent: true}
	first, err := v.Open(ctx, testfs.FilePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, first)
	second, err := v.Open(ctx, testfs.FilePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, second)
	reader, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Read: true, Coherent: true})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, reader)

	// Both writers start on an empty file. Every write must use the current
	// end, even after the other handle has advanced it and the reader saw EOF.
	for i, writer := range []gofs.File{first, second, first} {
		want := []byte{byte('a' + i)}
		testfs.WriteBytes(t, writer, want)
		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("after append %d, reader got %q, %v; want %q", i, got, err, want)
		}
	}
}

func TestLocalCloseRace(t *testing.T) {
	host := t.TempDir()
	for range 10 {
		v := localView(t, host)
		var group sync.WaitGroup
		for range 8 {
			group.Add(1)
			go func() {
				defer group.Done()
				i, err := v.Lstat(ctx, gofs.Root())
				if err != nil && !errors.Is(err, gofs.ErrClosed) || err == nil && i.Kind != gofs.KindDirectory {
					t.Error(i, err)
				}
			}()
		}
		localClose(t, v)
		group.Wait()
	}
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
		host := t.TempDir()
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
