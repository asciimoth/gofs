//go:build gofs_mounts

package gofs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func localMountDir(t *testing.T) string {
	t.Helper()
	work := os.Getenv("GOFS_MOUNT_DIR")
	if work == "" {
		t.Fatal("mount fixtures required: run just test-mounts")
	}
	return work
}

func TestOpenLocalMountsProcChecks(t *testing.T) {
	// Like procfs, the tmpfs fixture has root inode 1 and thread-self/fd.
	// Only the filesystem type distinguishes the two roots here.
	path := filepath.Join(localMountDir(t), "tmpfs")
	root, err := os.OpenFile(path, linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(root.Fd()), &st); err != nil || st.Ino != 1 {
		t.Fatalf("tmpfs root inode = %d, %v", st.Ino, err)
	}
	if dir, err := openProcFDDir(root, unix.Openat2); dir != nil {
		dir.Close()
		t.Fatal("accepted tmpfs as procfs")
	} else if !errors.Is(err, errInvalidProcRoot) {
		t.Fatalf("unexpected tmpfs root error: %v", err)
	}

	// Exercise the separate entry check directly on a real bind mount.
	dir, err := os.OpenFile(filepath.Join(path, "thread-self/fd"), linuxSubFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	file, err := openProcFDEntry(dir, 7, unix.O_RDONLY, unix.Openat)
	if file != nil {
		file.Close()
		t.Fatal("opened a mounted descriptor entry")
	}
	expectLinuxFailure(t, localReopenError(MustPath("/file"), err), nil, unix.EXDEV, EffectNone)
}

// Force the pinned reopen path even on kernels with OPENAT2_REGULAR.
func TestOpenLocalMountsOverlayCopyUp(t *testing.T) {
	work := localMountDir(t)
	dir := filepath.Join(work, "overlay")
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// A second lookup by name could also trigger copy-up and produce
	// identical contents. Require the writable handle to come from the pin.
	open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
		if flags&(linuxRegular|linuxPath) == 0 {
			t.Fatalf("attempted stream open by name %q with flags %#x", name, flags)
		}
		return withoutRegularFlag(dir, name, flags, mode)
	}
	f, err := openLocalStream(context.Background(), root, MustPath("/seed"),
		OpenOptions{Write: true, Append: true}, open, linuxReopen)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("-updated")
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	for path, want := range map[string]string{
		"tmpfs/lower/seed": "original",
		"ext4/upper/seed":  "original-updated",
		"overlay/seed":     "original-updated",
	} {
		data, err := os.ReadFile(filepath.Join(work, path))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
		}
	}
}
