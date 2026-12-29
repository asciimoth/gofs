package native_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

// Check the fixture independently of OpenLocal's capability detection.
// Wine can report NTFS even when the underlying filesystem is different.
func TestWindowsNTFS(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + `\`
	path, err := windows.UTF16PtrFromString(root)
	windowsResult(t, err, nil)
	var flags, limit uint32
	var name [32]uint16
	windowsResult(t, windows.GetVolumeInformation(path, nil, 0, nil, &limit, &flags, &name[0], uint32(len(name))), nil)
	fs, drive := windows.UTF16ToString(name[:]), windows.GetDriveType(path)
	version := windows.RtlGetVersion()
	t.Logf("Windows build %d, %s, %s %s, drive type %d, flags %#x, component limit %d",
		version.BuildNumber, runtime.Version(), root, fs, drive, flags, limit)
	if windowsOnWine() || fs != "NTFS" || drive != windows.DRIVE_FIXED {
		if os.Getenv("GOFS_REQUIRE_NTFS") == "true" {
			t.Fatal("Windows CI requires a native local NTFS temporary directory")
		}
		t.Skip("requires native local NTFS")
	}

	t.Run("streams", testNTFSStreams)
	t.Run("unpaired-surrogate", testNTFSUnpairedSurrogate)
	t.Run("sparse-append", testNTFSSparseAppend)
	t.Run("denied-write", testNTFSDeniedWrite)
	t.Run("delete-pending", testNTFSDeletePending)
}

func testNTFSStreams(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	file := filepath.Join(host, "file")
	windowsResult(t, os.WriteFile(file, []byte("main"), 0600), nil)
	windowsResult(t, os.WriteFile(file+":extra", []byte("other"), 0600), nil)
	v := windowsView(t, host)
	ordinary := gofs.MustPath("/file")
	for _, name := range []string{"/file:extra", "/file:extra:$DATA", "/file::$DATA"} {
		p := gofs.MustPath(name)
		f, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Truncate: true})
		if f != nil {
			f.Close()
			t.Fatalf("opened stream %q", name)
		}
		windowsResult(t, err, gofs.ErrInvalidName)
		windowsResult(t, v.Remove(ctx, p), gofs.ErrInvalidName)
		windowsResult(t, v.Rename(ctx, ordinary, p, gofs.RenameOptions{Replace: true}), gofs.ErrInvalidName)
		windowsResult(t, v.Rename(ctx, p, ordinary, gofs.RenameOptions{Replace: true}), gofs.ErrInvalidName)
	}
	windowsRead(t, v, "/file", "main")
	if data, err := os.ReadFile(file + ":extra"); err != nil || string(data) != "other" {
		t.Fatalf("alternate stream after refusals = %q, %v", data, err)
	}
}

func testNTFSUnpairedSurrogate(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	// Construct and remove the name as code units. Decoding it through a
	// Go string could select a real U+FFFD instead.
	path, err := windows.UTF16FromString(host + `\`)
	windowsResult(t, err, nil)
	path = append(path[:len(path)-1], 0xd800, 0)
	h, err := windows.CreateFile(&path[0], windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, 0, 0)
	windowsResult(t, err, nil)
	defer func() { windowsResult(t, windows.DeleteFile(&path[0]), nil) }()
	windowsResult(t, windows.CloseHandle(h), nil)

	v := windowsView(t, host)
	d, err := v.OpenDir(ctx, gofs.Root())
	windowsResult(t, err, nil)
	defer d.Close()
	entries, err := d.ReadDir(ctx, 0)
	windowsResult(t, err, gofs.ErrInvalidName)
	var failure *gofs.OpError
	if len(entries) != 0 || !errors.As(err, &failure) || failure.Component.IsValid() || !strings.Contains(err.Error(), "UTF-16LE 00d8") {
		t.Fatalf("malformed name yielded %+v, %v", entries, err)
	}
	if entries, again := d.ReadDir(ctx, 1); len(entries) != 0 || again != err {
		t.Fatalf("lost terminal error: %+v, %v", entries, again)
	}
}

func testNTFSSparseAppend(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	file := filepath.Join(host, "sparse")
	// Cross the low DWORD boundary without allocating four GiB of data.
	seed, err := os.Create(file)
	windowsResult(t, err, nil)
	var returned uint32
	err = windows.DeviceIoControl(windows.Handle(seed.Fd()), windows.FSCTL_SET_SPARSE, nil, 0, nil, 0, &returned, nil)
	windowsResult(t, seed.Close(), nil)
	windowsResult(t, err, nil)

	v := windowsView(t, host)
	p := gofs.MustPath("/sparse")
	f, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Append: true})
	windowsResult(t, err, nil)
	defer f.Close()
	const offset = 1<<32 + 3
	windowsResult(t, f.Truncate(ctx, offset), nil)
	if n, err := f.Write([]byte("end")); err != nil || n != 3 {
		t.Fatalf("append = %d, %v", n, err)
	}
	if size, err := f.Size(ctx); err != nil || size != offset+3 {
		t.Fatalf("size after append = %d, %v", size, err)
	}
	info, err := v.Lstat(ctx, p)
	if err != nil || !info.SizeKnown || info.Size != offset+3 {
		t.Fatalf("Lstat after append = %+v, %v", info, err)
	}
	reader, err := os.Open(file)
	windowsResult(t, err, nil)
	defer reader.Close()
	var tail [6]byte
	if n, err := reader.ReadAt(tail[:], 1<<32); err != nil || n != len(tail) || string(tail[:]) != "\x00\x00\x00end" {
		t.Fatalf("sparse tail = %q, %d, %v", tail, n, err)
	}
}

func testNTFSDeniedWrite(t *testing.T) {
	host := t.TempDir()
	file := filepath.Join(host, "file")
	windowsResult(t, os.WriteFile(file, []byte("keep"), 0600), nil)
	// Deny FILE_WRITE_DATA alone. Reading and deleting the fixture still work.
	sd, err := windows.SecurityDescriptorFromString("D:(D;;0x2;;;WD)(A;;FA;;;OW)")
	windowsResult(t, err, nil)
	acl, _, err := sd.DACL()
	windowsResult(t, err, nil)
	windowsResult(t, windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil), nil)

	v := windowsView(t, host)
	p := gofs.MustPath("/file")
	f, err := v.Open(context.Background(), p, gofs.OpenOptions{Write: true, Create: true, Truncate: true})
	if f != nil {
		f.Close()
		t.Fatal("opened a file with denied write access")
	}
	windowsResult(t, err, gofs.ErrPermission)
	if !errors.Is(err, windows.STATUS_ACCESS_DENIED) || !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("lost native access denial: %v", err)
	}
	windowsRead(t, v, "/file", "keep")
}

func testNTFSDeletePending(t *testing.T) {
	ctx := context.Background()
	host := t.TempDir()
	file := filepath.Join(host, "file")
	windowsResult(t, os.WriteFile(file, []byte("old"), 0600), nil)
	v := windowsView(t, host)
	p := gofs.MustPath("/file")
	reader, err := v.Open(ctx, p, gofs.OpenOptions{})
	windowsResult(t, err, nil)
	defer reader.Close()

	// Closing a delete-on-close handle while another file object is live
	// leaves the name pending classic deletion, even on modern NTFS.
	path, err := windows.UTF16PtrFromString(file)
	windowsResult(t, err, nil)
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(path, windows.DELETE, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	windowsResult(t, err, nil)
	windowsResult(t, windows.CloseHandle(h), nil)
	f, err := v.Open(ctx, p, gofs.OpenOptions{Create: true})
	if f != nil {
		f.Close()
		t.Fatal("created or opened a delete-pending name")
	}
	code, effect := gofs.Classify(err)
	if code != nil || effect != gofs.EffectNone ||
		!errors.Is(err, windows.STATUS_DELETE_PENDING) || !errors.Is(err, windows.STATUS_DELETE_PENDING.Errno()) {
		t.Fatalf("pending deletion: %v (%v, %v)", err, code, effect)
	}
	if data, err := io.ReadAll(reader); err != nil || string(data) != "old" {
		t.Fatalf("held reader during pending deletion = %q, %v", data, err)
	}
	windowsResult(t, reader.Close(), nil)
	_, err = v.Lstat(ctx, p)
	windowsResult(t, err, gofs.ErrNotExist)
	f, err = v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true})
	windowsResult(t, err, nil)
	windowsResult(t, f.Close(), nil)
}
