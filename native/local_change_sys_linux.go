package native

import (
	"os"
	"runtime"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// Generated files can expose a placeholder st_size. Ordinary storage must
// provide an authoritative logical length (see OpenLocal).
func linuxSizeSupport(fd *os.File) error {
	defer runtime.KeepAlive(fd)
	var st unix.Statfs_t
	if err := unix.Fstatfs(int(fd.Fd()), &st); err != nil {
		return err
	}
	switch uint32(st.Type) {
	case unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.DEBUGFS_MAGIC, unix.TRACEFS_MAGIC,
		unix.CGROUP_SUPER_MAGIC, unix.CGROUP2_SUPER_MAGIC, unix.SECURITYFS_MAGIC:
		return gofs.ErrNotSupported
	}
	return nil
}

func linuxMkdir(dir *os.File, name string, mode gofs.Mode) error {
	defer runtime.KeepAlive(dir)
	return unix.Mkdirat(int(dir.Fd()), name, uint32(mode))
}

func linuxUnlink(dir *os.File, name string, directory bool) error {
	defer runtime.KeepAlive(dir)
	flags := 0
	if directory {
		flags = unix.AT_REMOVEDIR
	}
	return unix.Unlinkat(int(dir.Fd()), name, flags)
}

func linuxCheckRenameParent(dir *os.File) error {
	defer runtime.KeepAlive(dir)
	return unix.Faccessat2(int(dir.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS)
}

// The single-path helpers already describe this Rename. Lift their stage
// and cause into the two-path diagnostic without unwrapping a caller's
// cancellation cause or a join containing an independent close failure.
func linuxRenameDetails(src, dst gofs.Path, err error) (string, error) {
	e, ok := err.(*gofs.OpError)
	if !ok || e == nil || e.Op != "Rename" {
		return "", err
	}
	if src != dst && e.Path == dst {
		return "destination " + e.Stage, e.Err
	}
	return e.Stage, e.Err
}

func linuxRename(from *os.File, oldName string, to *os.File, newName string, replace bool) error {
	defer runtime.KeepAlive(from)
	defer runtime.KeepAlive(to)
	src, dst := int(from.Fd()), int(to.Fd())
	if replace {
		return unix.Renameat(src, oldName, dst, newName)
	}
	return unix.Renameat2(src, oldName, dst, newName, unix.RENAME_NOREPLACE)
}

func linuxSymlink(dir *os.File, name, text string) error {
	defer runtime.KeepAlive(dir)
	return unix.Symlinkat(text, int(dir.Fd()), name)
}

func linuxReadlink(fd *os.File, buf []byte) (int, error) {
	defer runtime.KeepAlive(fd)
	return unix.Readlinkat(int(fd.Fd()), "", buf)
}

const literalFD = unix.AT_EMPTY_PATH | unix.AT_SYMLINK_NOFOLLOW

func linuxChmod(fd *os.File, mode uint32) error {
	defer runtime.KeepAlive(fd)
	return unix.Fchmodat(int(fd.Fd()), "", mode, literalFD)
}

// The kernel takes 32-bit unsigned IDs, even on 32-bit architectures where
// the syscall wrapper's int is signed. All ones means leave unchanged.
func linuxID(p gofs.OptionalPrincipal, authority, scheme string) (int, bool) {
	if !p.Set {
		return -1, true
	}
	if p.Value.Authority != authority || p.Value.Scheme != scheme {
		return 0, false
	}
	id, err := strconv.ParseUint(p.Value.ID, 10, 32)
	if err != nil || id == 1<<32-1 || strconv.FormatUint(id, 10) != p.Value.ID {
		return 0, false
	}
	return int(id), true
}

func linuxChown(fd *os.File, owner, group gofs.OptionalPrincipal) error {
	defer runtime.KeepAlive(fd)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	authority := localAuthority()
	uid, ok := linuxID(owner, authority, "unix-uid")
	gid, valid := linuxID(group, authority, "unix-gid")
	if !ok || !valid {
		return gofs.ErrNotSupported
	}
	return unix.Fchownat(int(fd.Fd()), "", uid, gid, literalFD)
}

func linuxSetTime(fd *os.File, t time.Time) error {
	defer runtime.KeepAlive(fd)
	ts, err := unix.TimeToTimespec(t)
	if err != nil {
		return gofs.ErrNotSupported
	}
	return unix.UtimesNanoAt(int(fd.Fd()), "", []unix.Timespec{{Nsec: unix.UTIME_OMIT}, ts}, literalFD)
}
