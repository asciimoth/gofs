//go:build linux || (darwin && !ios)

package native_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

// Darwin's default TMPDIR often starts with /var, a symlink. Resolve
// only the test fixture's path before asking OpenLocal to reject links.
func localTempDir(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(absoluteTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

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
	v := localView(t, localTempDir(t))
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
	host := localTempDir(t)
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

func TestLocalReadlinkBufferBoundaries(t *testing.T) {
	v := localView(t, localTempDir(t))
	testfs.OwnHandle(t, v)
	// readlinkat fills the whole buffer both on exact fit and truncation.
	// Check the last raw byte survives either case.
	for _, size := range []int{255, 256, 257, 511, 512, 513} {
		target := gofs.NewLinkTarget(strings.Repeat("x", size-1) + "\xff")
		testfs.CheckMutation(t, v.CreateSymlink(ctx, testfs.FilePath, target, gofs.SymlinkOptions{}), nil)
		if got, err := v.Readlink(ctx, testfs.FilePath); err != nil || got != target {
			t.Fatalf("Readlink of %d bytes = %q, %v", size, got, err)
		}
		testfs.CheckMutation(t, v.Remove(ctx, testfs.FilePath), nil)
	}
}

func TestLocalFIFOAdmission(t *testing.T) {
	host := localTempDir(t)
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

func TestLocalValidationAndCursor(t *testing.T) {
	host := localTempDir(t)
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

func TestLocalLargeDirectoryBatches(t *testing.T) {
	host := localTempDir(t)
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

func TestLocalConformance(t *testing.T) {
	checkLocalConformance(t, localTempDir(t))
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
	checkLocalIndependentAppenders(t, localTempDir(t))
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
	host := localTempDir(t)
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
