package native

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

func TestLocalReopenRejectsInvalidProcRoot(t *testing.T) {
	for _, fixture := range []struct {
		name     string
		path     string
		wantType int64
	}{
		{name: "ordinary directory", path: t.TempDir()},
		{name: "procfs subdirectory", path: "/proc/self"},
		// These mount roots can have the same inode number and file type
		// as /proc. Their filesystem types bracket PROC_SUPER_MAGIC.
		{name: "tmpfs root", path: "/dev/shm", wantType: unix.TMPFS_MAGIC},
		{name: "devpts root", path: "/dev/pts", wantType: unix.DEVPTS_SUPER_MAGIC},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			root, err := os.OpenFile(fixture.path, linuxSubFlags, 0)
			if fixture.wantType != 0 && errors.Is(err, os.ErrNotExist) {
				t.Skipf("%s is unavailable", fixture.path)
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := root.Close(); err != nil {
					t.Error(err)
				}
			})
			if fixture.wantType != 0 {
				var fs unix.Statfs_t
				if err := unix.Fstatfs(int(root.Fd()), &fs); err != nil {
					t.Fatal(err)
				}
				var st unix.Stat_t
				if err := unix.Fstat(int(root.Fd()), &st); err != nil {
					t.Fatal(err)
				}
				if int64(fs.Type) != fixture.wantType || st.Ino != 1 {
					t.Skipf("%s does not expose the expected mount root", fixture.path)
				}
			}
			dir, err := openProcFDDir(root, func(int, string, *unix.OpenHow) (int, error) {
				t.Errorf("attempted lookup from invalid procfs root %q", fixture.path)
				return -1, unix.ENOENT
			})
			if dir != nil {
				dir.Close()
				t.Fatalf("accepted %q as procfs root", fixture.path)
			}
			if err == nil {
				t.Fatalf("missing validation error for %q", fixture.path)
			}
			expectLinuxFailure(t, localReopenError(gofs.MustPath("/file"), err), nil, errInvalidProcRoot, gofs.EffectNone)
		})
	}
}

func TestLocalProcFDDirectoryFailure(t *testing.T) {
	root, err := os.OpenFile("/proc", linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	openDir := func(fd int, path string, how *unix.OpenHow) (int, error) {
		want := unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_MAGICLINKS,
		}
		if fd != int(root.Fd()) || path != "thread-self/fd" || *how != want {
			t.Errorf("unexpected procfs directory request: descriptor %d, path %q, flags %+v", fd, path, how)
		}
		return -1, unix.ENOENT
	}
	checkFailure := func(stage string, cause error) {
		t.Helper()
		dir, err := openProcFDDir(root, openDir)
		if dir != nil {
			dir.Close()
			t.Fatalf("unexpected directory after %s failure", stage)
		}
		var se *os.SyscallError
		if !errors.As(err, &se) || se.Syscall != stage || !errors.Is(err, cause) {
			t.Fatalf("expected %s to fail with %v, got %v", stage, cause, err)
		}
	}
	checkFailure("open procfs fd directory", unix.ENOENT)
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	checkFailure("stat procfs", unix.EBADF)
}

func TestLocalProcFDMissingEntry(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dir, err := os.OpenFile("/proc/thread-self/fd", linuxSubFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	// No descriptor table can contain this index. The failure must come
	// from checking the entry, before the final open follows a magic link.
	file, err := openProcFDEntry(dir, math.MaxInt32, unix.O_RDONLY, unix.Openat)
	if file != nil {
		file.Close()
		t.Fatal("opened a missing descriptor entry")
	}
	var se *os.SyscallError
	if !errors.As(err, &se) || se.Syscall != "check procfs fd entry" {
		t.Fatalf("missing descriptor entry: %v", err)
	}
	expectLinuxFailure(t, localReopenError(gofs.MustPath("/file"), err), nil, unix.ENOENT, gofs.EffectNone)
}

// An interruption can be retried on the same pin. A subsequent refusal
// from the selected filesystem must stop the open with its own diagnostic.
func TestLocalProcFDEntryInterrupted(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pin, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	dir, err := os.OpenFile("/proc/thread-self/fd", linuxSubFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	number := int(pin.Fd())
	name := strconv.Itoa(number)
	const flags = unix.O_WRONLY | unix.O_APPEND | unix.O_NOCTTY
	calls := 0
	openat := func(fd int, path string, got int, mode uint32) (int, error) {
		if fd != int(dir.Fd()) || path != name || got != flags|unix.O_CLOEXEC || mode != 0 {
			t.Fatalf("unexpected openat(%d, %q, %#x, %#o)", fd, path, got, mode)
		}
		calls++
		switch calls {
		case 1:
			return -1, unix.EINTR
		case 2:
			return -1, unix.EOPNOTSUPP
		default:
			t.Fatal("retried a filesystem refusal")
			return -1, unix.EIO
		}
	}
	file, err := openProcFDEntry(dir, number, flags, openat)
	if file != nil {
		file.Close()
		t.Fatal("opened a refused descriptor")
	}
	var pe *os.PathError
	if !errors.As(err, &pe) || pe.Op != "open" || pe.Path != dir.Name()+"/"+name {
		t.Fatalf("missing numbered entry diagnostic: %v", err)
	}
	expectLinuxFailure(t, localReopenError(gofs.MustPath("/file"), err), nil, unix.EOPNOTSUPP, gofs.EffectNone)
}

// A duplicated fd looks like a clone in an ownership test. When the kernel
// supplies mount IDs, check that open_tree actually detached the directory.
func TestLocalProcFDMountIdentity(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	root, err := os.OpenFile("/proc", linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	source, err := openProcFDDir(root, unix.Openat2)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := cloneProcFDDir(source, unix.OpenTree)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	mountID := func(f *os.File) uint64 {
		t.Helper()
		var st unix.Statx_t
		err := unix.Statx(int(f.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &st)
		if statUnavailable(err) || (err == nil && st.Mask&unix.STATX_MNT_ID == 0) {
			t.Skip("statx mount IDs unavailable")
		}
		if err != nil {
			t.Fatal(err)
		}
		return st.Mnt_id
	}
	original, current := mountID(root), mountID(dir)
	switch os.Getenv("GOFS_PROC_MODE") {
	case "ordinary":
		if current != original {
			t.Fatal("ordinary profile unexpectedly cloned the procfs mount")
		}
	case "detached":
		if current == original {
			t.Fatal("detached profile reused the original procfs mount")
		}
	}
	if os.Getenv("GOFS_MISSING") == "open_tree" && dir != source {
		t.Fatal("expected reopening on the original mount")
	}
	if (original == current) != (dir == source) {
		t.Fatalf("procfs mount %d, fd directory mount %d, reused source %t", original, current, dir == source)
	}
	t.Logf("procfs mount %d, fd directory mount %d", original, current)
}

func TestLocalProcFDCloneOutcomes(t *testing.T) {
	root, err := os.OpenFile("/proc", linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	for _, tc := range []struct {
		name        string
		cause       syscall.Errno
		reuse       bool
		closeSource bool
	}{
		{name: "success"},
		{name: "permission", cause: unix.EPERM, reuse: true},
		{name: "access", cause: unix.EACCES, reuse: true},
		{name: "missing syscall", cause: unix.ENOSYS, reuse: true},
		{name: "unsupported", cause: unix.EOPNOTSUPP, reuse: true},
		{name: "unsupported flags", cause: unix.EINVAL, reuse: true},
		{name: "io failure", cause: unix.EIO},
		{name: "descriptor limit", cause: unix.EMFILE},
		{name: "release after success", closeSource: true},
		{name: "release after failure", cause: unix.EIO, closeSource: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			source, err := openProcFDDir(root, unix.Openat2)
			if err != nil {
				t.Fatal(err)
			}
			original := int(source.Fd())
			cloned := -1
			called := false
			openTree := func(fd int, path string, flags uint) (int, error) {
				called = true
				want := uint(unix.AT_EMPTY_PATH | unix.OPEN_TREE_CLONE | unix.OPEN_TREE_CLOEXEC)
				if fd != original || path != "" || flags != want {
					t.Fatalf("OpenTree(%d, %q, %#x), want (%d, empty path, %#x)", fd, path, flags, original, want)
				}
				if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
					t.Errorf("procfs directory descriptor flags = %#x, %v", flags, err)
				}
				if tc.closeSource {
					defer source.Close() // Force the helper's release to fail.
				}
				if tc.cause != 0 {
					return -1, tc.cause
				}
				// Model ownership of a successful clone without requiring CAP_SYS_ADMIN.
				cloned, err = unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
				if err != nil {
					t.Fatal(err)
				}
				return cloned, nil
			}
			dir, err := cloneProcFDDir(source, openTree)
			if dir != nil {
				defer dir.Close()
			}
			if !called {
				t.Fatal("did not request a mount clone")
			}
			if tc.reuse {
				if err != nil || dir != source || int(source.Fd()) != original {
					t.Fatalf("expected live source after %v, got %v, %v", tc.cause, dir, err)
				}
				return
			}
			if source.Fd() != ^uintptr(0) {
				t.Error("original procfs directory descriptor is still open")
			}
			if tc.cause != 0 {
				var se *os.SyscallError
				if dir != nil || !errors.As(err, &se) || se.Syscall != "clone procfs fd directory" || !errors.Is(err, tc.cause) {
					t.Fatalf("unexpected clone failure returned %v, %v", dir, err)
				}
			}
			if tc.closeSource {
				if dir != nil || !errors.Is(err, os.ErrClosed) {
					t.Fatalf("release failure returned %v, %v", dir, err)
				}
				if cloned >= 0 {
					if _, err := unix.FcntlInt(uintptr(cloned), unix.F_GETFD, 0); err != unix.EBADF {
						t.Errorf("discarded clone still open: %v", err)
					}
				}
			} else if tc.cause == 0 && (err != nil || dir == nil || int(dir.Fd()) != cloned || dir.Name() != "/proc/thread-self/fd") {
				t.Fatalf("procfs directory = %v, %v, want descriptor %d", dir, err, cloned)
			}
		})
	}
}

// Exercise the complete path from selection through release. Neither an
// invalid root nor a failed clone can authorize a new lookup or truncation.
func TestLocalReopenSetupFailure(t *testing.T) {
	for _, tc := range []struct {
		name, root string
		want       error
	}{
		{"invalid root", "/proc/self", errInvalidProcRoot},
		{"clone failure", "/proc", unix.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := t.TempDir()
			if err := os.WriteFile(host+"/file", []byte("original"), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.Open(host)
			if err != nil {
				t.Fatal(err)
			}
			proc, err := os.OpenFile(tc.root, linuxSubFlags, 0)
			if err != nil {
				t.Fatal(err)
			}
			var pin *os.File
			open := func(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
				if pin != nil {
					t.Fatalf("retried %q after setup failure", name)
				}
				return withoutRegularFlag(dir, name, flags, mode)
			}
			clone := func(int, string, uint) (int, error) {
				if proc.Fd() != ^uintptr(0) {
					t.Error("procfs root still open at clone")
				}
				return -1, unix.EIO
			}
			reopen := func(selected *os.File, flags int) (*os.File, error) {
				pin = selected
				return reopenFromProcRoot(proc, pin, flags, clone)
			}
			opts := gofs.OpenOptions{Write: true, Create: true, Truncate: true}
			file, err := openLocalStream(context.Background(), root, gofs.MustPath("/file"), opts, open, reopen)
			if file != nil {
				file.Close()
				t.Fatal("returned a file after failed setup")
			}
			expectLinuxFailure(t, err, nil, tc.want, gofs.EffectNone)
			if pin == nil || pin.Fd() != ^uintptr(0) || proc.Fd() != ^uintptr(0) {
				t.Fatal("expected both the procfs root and the pin to be released")
			}
			if got, err := os.ReadFile(host + "/file"); err != nil || string(got) != "original" {
				t.Fatalf("file after failed setup = %q, %v", got, err)
			}
		})
	}
}

func TestLocalReopenDescriptorExhaustion(t *testing.T) {
	const child = "gofs-reopen-descriptor-exhaustion"
	if os.Args[len(os.Args)-1] != child {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLocalReopenDescriptorExhaustion$", "--", child)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("descriptor exhaustion subprocess: %v\n%s", err, output)
		}
		return
	}
	path := t.TempDir() + "/file"
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	pin, err := os.OpenFile(path, linuxLstatFlags, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	dir, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	// F_DUPFD_CLOEXEC picks the lowest free descriptor. Cap the table
	// just above the second duplicate so even inherited fds are accounted for.
	// Free stdin in this child so the first slot tests descriptor zero.
	if err := os.Stdin.Close(); err != nil {
		t.Fatal(err)
	}
	first, err := localDup(pin)
	if err != nil {
		t.Fatal(err)
	}
	second, err := localDup(pin)
	if err != nil {
		t.Fatal(err)
	}
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	capped := unix.Rlimit{Cur: uint64(second.Fd()) + 1, Max: limit.Max}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &capped); err != nil {
		t.Fatal(err)
	}
	// Even if a descriptor leaks, TempDir cleanup needs room to run.
	defer func() {
		if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limit); err != nil {
			t.Error(err)
		}
	}()

	checkBind := func(stage string) {
		t.Helper()
		view, err := OpenLocalFromFile(dir, LocalOptions{})
		var op *gofs.OpError
		if view != nil || !errors.As(err, &op) || op.Op != "OpenLocalFromFile" || op.Path != gofs.Root() || op.Stage != stage {
			t.Fatalf("exhausted bind = %v, %v", view, err)
		}
		expectLinuxFailure(t, err, nil, unix.EMFILE, gofs.EffectNone)
		if _, err := dir.Stat(); err != nil {
			t.Fatal(err)
		}
	}
	checkBind("duplicate")
	view, err := OpenLocal("/selected", LocalOptions{})
	var op *gofs.OpError
	if view != nil || !errors.As(err, &op) || op.Op != "OpenLocal" || op.Path != gofs.MustPath("/selected") || op.Stage != "bootstrap" {
		t.Fatalf("exhausted bootstrap = %v, %v", view, err)
	}
	expectLinuxFailure(t, err, nil, unix.EMFILE, gofs.EffectNone)
	file, err := linuxReopen(pin, unix.O_RDONLY)
	var pe *os.PathError
	if file != nil || !errors.As(err, &pe) || pe.Op != "open" || pe.Path != "/proc" || !errors.Is(err, unix.EMFILE) {
		t.Fatalf("exhausted procfs root open = %v, %v", file, err)
	}
	// Leave room for /proc itself. The directory lookup must return the
	// allocation error and release the root descriptor along the way.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	checkBind("probe")
	checkBind("probe") // The failed probe must release the only free slot.
	file, err = linuxReopen(pin, unix.O_RDONLY)
	var se *os.SyscallError
	if file != nil || !errors.As(err, &se) || se.Syscall != "open procfs fd directory" || !errors.Is(err, unix.EMFILE) {
		t.Fatalf("exhausted procfs directory open = %v, %v", file, err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	// With two slots the duplicate and probe fit. While the view is
	// live the released duplicate must leave room for a root reference.
	view, err = OpenLocalFromFile(dir, LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sub, err := view.Sub(context.Background(), gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(view.Close(), sub.Close()); err != nil {
		t.Fatal(err)
	}
	// Force the final open to refuse the magic link, even as root.
	// A leak on failure or success leaves too few slots for the next reopen.
	file, err = linuxReopen(pin, unix.O_RDONLY|unix.O_NOFOLLOW)
	entry := "/proc/thread-self/fd/" + strconv.Itoa(int(pin.Fd()))
	if file != nil || !errors.As(err, &pe) || pe.Op != "open" || pe.Path != entry || !errors.Is(err, unix.ELOOP) {
		t.Fatalf("no-follow reopen = %v, %v", file, err)
	}
	for i := 0; i < 2; i++ {
		file, err = linuxReopen(pin, unix.O_RDONLY)
		if err != nil {
			t.Fatalf("reopen %d with two free descriptors: %v", i+1, err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
