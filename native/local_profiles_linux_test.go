//go:build gofs_profiles

package native_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
)

// scripts/test-syscalls.sh runs each case in separate testfs.Control and traced
// processes. There are no capability skips inside a claimed profile.
func TestLinuxProfileOpenat2(t *testing.T) {
	host := t.TempDir()
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, dir)
	check := func(operation string, path gofs.Path, v gofs.FS, err error) {
		t.Helper()
		if os.Getenv("GOFS_MISSING") == "openat2" {
			requireLocalError(t, err, gofs.ErrNotSupported)
			var op *gofs.OpError
			if v != nil || !errors.As(err, &op) || op.Op != operation || op.Path != path ||
				op.Stage != "probe" || !errors.Is(err, unix.ENOSYS) {
				t.Fatal(v, err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		localClose(t, v)
	}
	// Bound the trace so opens by fixture setup, cleanup and coverage
	// reporting cannot be mistaken for an unscoped retry.
	fmt.Println("begin constructors")
	for _, path := range []string{"/", host} {
		v, err := native.OpenLocal(path, native.LocalOptions{})
		check("OpenLocal", gofs.MustPath(path), v, err)
	}
	v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
	check("OpenLocalFromFile", gofs.Root(), v, err)
	fmt.Println("end constructors")
	if _, err := dir.Stat(); err != nil {
		t.Fatal(err)
	}
}

// Keep both public opens on one thread. The runner can then target just
// the two regular-file probes by their per-thread openat2 call numbers.
func TestLinuxProfileOpenTree(t *testing.T) {
	host := t.TempDir()
	name := host + "/file"
	if err := os.WriteFile(name, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(host)
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, dir)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, v)
	var handles [2]gofs.File
	for i := range handles {
		handles[i], err = v.Open(ctx, testfs.FilePath, gofs.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer localClose(t, handles[i])
	}
	if err := os.Rename(name, host+"/old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, h := range handles {
		if data, err := io.ReadAll(h); err != nil || string(data) != "original" {
			t.Fatalf("read after name reuse = %q, %v", data, err)
		}
	}
}

func TestLinuxProfileStatx(t *testing.T) {
	host := os.Getenv("GOFS_TIME_DIR")
	if host == "" {
		t.Fatal("time64 fixture required: run just test-syscalls")
	}
	v := localView(t, host)
	defer localClose(t, v)
	info, err := v.Lstat(ctx, testfs.FilePath)
	if err != nil || !info.IsRegular() || !info.SizeKnown || info.Size != 4 {
		t.Fatal(info, err)
	}
	want := time.Date(2040, 1, 2, 3, 4, 5, 123456789, time.UTC)
	known := runtime.GOARCH != "386" || os.Getenv("GOFS_MISSING") != "statx"
	if info.ModTimeKnown != known || known && !info.ModTime.Equal(want) {
		t.Fatalf("Lstat = %+v, want time %v known=%t", info, want, known)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, d)
	entries, err := d.ReadDir(ctx, 1)
	if err != nil || len(entries) != 1 || entries[0].Name.String() != "file" || entries[0].Info != info {
		t.Fatalf("ReadDir = %v, %v, want %+v", entries, err, info)
	}
}

func TestLinuxProfileFchmodat2(t *testing.T) {
	host := t.TempDir()
	if err := os.WriteFile(host+"/file", []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	v := localView(t, host)
	defer localClose(t, v)
	err := v.Chmod(ctx, testfs.FilePath, 0400)
	want := os.FileMode(0400)
	if os.Getenv("GOFS_MISSING") == "fchmodat2" {
		requireLocalError(t, err, gofs.ErrNotSupported)
		// unix.Fchmodat translates ENOSYS with AT_EMPTY_PATH.
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Chmod" || op.Path != testfs.FilePath ||
			op.Stage != "update" || !errors.Is(err, unix.EOPNOTSUPP) {
			t.Fatal(err)
		}
		want = 0600
	} else if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(host + "/file"); err != nil || st.Mode() != want {
		t.Fatal(st, err)
	}
}

func TestLinuxProfileFaccessat2(t *testing.T) {
	checkProfileRename(t, "file", false)
	checkProfileRename(t, "other", true)
}

func TestLinuxProfileRenameat2(t *testing.T) {
	checkProfileRename(t, "other", false)
}

func checkProfileRename(t *testing.T, dst string, replace bool) {
	t.Helper()
	host := t.TempDir()
	want := map[string]string{"file": "source"}
	if replace || dst == "file" {
		want["other"] = "destination"
	}
	for name, data := range want {
		if err := os.WriteFile(host+"/"+name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	v := localView(t, host)
	defer localClose(t, v)
	target := gofs.MustPath("/" + dst)
	err := v.Rename(ctx, testfs.FilePath, target, gofs.RenameOptions{Replace: replace})
	if missing := os.Getenv("GOFS_MISSING"); missing != "" {
		requireLocalError(t, err, gofs.ErrNotSupported)
		stage := "renameat"
		if missing == "faccessat2" {
			stage = "parent access"
		}
		var op *gofs.OpError
		if !errors.As(err, &op) || op.Op != "Rename" || op.Path != testfs.FilePath || op.NewPath != target ||
			op.Stage != stage || !errors.Is(err, unix.ENOSYS) {
			t.Fatal(err)
		}
	} else if err != nil {
		t.Fatal(err)
	} else if dst != "file" {
		delete(want, "file")
		want[dst] = "source"
	}
	entries, err := os.ReadDir(host)
	if err != nil || len(entries) != len(want) {
		t.Fatal(entries, err)
	}
	for name, data := range want {
		if got, err := os.ReadFile(host + "/" + name); err != nil || string(got) != data {
			t.Fatalf("%s = %q, %v, want %q", name, got, err, data)
		}
	}
}
