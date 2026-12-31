package native

import (
	"os"
	"runtime"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// Generated files can expose a placeholder st_size. Ordinary storage must
// provide an authoritative logical length (see OpenLocal).
func localSizeSupport(fd *os.File) error {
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

func linuxCheckRenameParent(dir *os.File) error {
	defer runtime.KeepAlive(dir)
	return unix.Faccessat2(int(dir.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS)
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

const literalFD = unix.AT_EMPTY_PATH | unix.AT_SYMLINK_NOFOLLOW

func localChmod(fd *os.File, name string, mode uint32) error {
	defer runtime.KeepAlive(fd)
	return unix.Fchmodat(int(fd.Fd()), name, mode, literalFD)
}

func localChown(fd *os.File, name string, owner, group gofs.OptionalPrincipal) error {
	defer runtime.KeepAlive(fd)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	authority := localAuthority()
	uid, ok := parseLocalID(owner, authority, "unix-uid")
	gid, valid := parseLocalID(group, authority, "unix-gid")
	if !ok || !valid {
		return gofs.ErrNotSupported
	}
	return unix.Fchownat(int(fd.Fd()), name, uid, gid, literalFD)
}

func localSetTime(fd *os.File, name string, t time.Time) error {
	defer runtime.KeepAlive(fd)
	ts, err := unix.TimeToTimespec(t)
	if err != nil {
		return gofs.ErrNotSupported
	}
	return unix.UtimesNanoAt(int(fd.Fd()), name, []unix.Timespec{{Nsec: unix.UTIME_OMIT}, ts}, literalFD)
}
