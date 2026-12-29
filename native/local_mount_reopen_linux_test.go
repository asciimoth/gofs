//go:build gofs_mounts

package native

import "github.com/asciimoth/gofs"

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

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
	expectLinuxFailure(t, localReopenError(gofs.MustPath("/file"), err), nil, unix.EXDEV, gofs.EffectNone)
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
	f, err := openLocalStream(context.Background(), root, gofs.MustPath("/seed"),
		gofs.OpenOptions{Write: true, Append: true}, open, linuxReopen)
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

// Run each layout in a fresh process. In particular, no earlier successful
// stat may have populated the boot ID cache.
func TestProcMount(t *testing.T) {
	mode := os.Getenv("GOFS_PROC_MODE")
	t.Logf("procfs layout=%s", mode)
	if localBootID.id.Load() != nil {
		t.Fatal("boot ID already cached")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var fs unix.Statfs_t
	if err := unix.Statfs("/proc", &fs); err != nil || fs.Type != unix.PROC_SUPER_MAGIC {
		t.Fatal(fs, err)
	}
	if mode == "readonly" && fs.Flags&unix.ST_RDONLY == 0 {
		t.Fatal("procfs is writable")
	}

	host := localMountDir(t)
	v, err := OpenLocal(host, LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	principals := func(known bool) {
		t.Helper()
		info, err := v.Lstat(context.Background(), gofs.MustPath("/seed"))
		if err != nil || !info.IsRegular() || info.Owner.Set != known || info.Group.Set != known ||
			(localBootID.id.Load() != nil) != known {
			t.Fatalf("want principals known=%t, got %+v, %v", known, info, err)
		}
	}
	restricted := mode == "masked" || mode == "subset"
	if restricted {
		if _, err := os.Stat("/proc/sys/kernel/random/boot_id"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("boot ID unexpectedly available: %v", err)
		}
	}
	principals(!restricted)
	pin, err := os.OpenFile(host+"/seed", linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	count := func() int {
		t.Helper()
		entries, err := os.ReadDir("/proc/thread-self/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	before := count()
	for range 32 {
		root, err := os.OpenFile("/proc", linuxSubFlags, 0)
		if err != nil {
			t.Fatal(err)
		}
		file, err := reopenFromProcRoot(root, pin, unix.O_RDONLY,
			func(int, string, uint) (int, error) { return -1, unix.EIO })
		if file != nil || !errors.Is(err, unix.EIO) {
			t.Fatal(file, err)
		}
	}
	if after := count(); after != before {
		t.Fatalf("descriptor count changed on setup failures: %d -> %d", before, after)
	}
	t.Logf("32 setup failures, %d descriptors before and after", before)

	// Observe the actual open_tree result while exercising the production
	// clone, release and magic-link lookup on this mount.
	root, err := os.OpenFile("/proc", linuxSubFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	cloned, attempted := false, false
	file, err := reopenFromProcRoot(root, pin, unix.O_RDONLY, func(fd int, name string, flags uint) (int, error) {
		n, err := unix.OpenTree(fd, name, flags)
		cloned, attempted = err == nil, true
		t.Logf("detached=%t open_tree error=%v", cloned, err)
		return n, err
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	if closeErr := file.Close(); err != nil || closeErr != nil || string(data) != "marker" {
		t.Fatal(string(data), err, closeErr)
	}
	if !attempted || cloned != (mode == "detached") || count() != before {
		t.Fatalf("unexpected clone or descriptor count in %s", mode)
	}
	if mode == "masked" {
		// The namespace owner restores /proc/sys after seeing this file.
		if err := os.WriteFile(host+"/ready", nil, 0600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat("/proc/sys/kernel/random/boot_id"); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("boot ID access was not restored")
			}
			time.Sleep(10 * time.Millisecond)
		}
		principals(true)
		t.Log("principals recovered in the same process")
	}
}
