package native

import (
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"
)

func readBootID(path string) (string, error) {
	data, err := os.ReadFile(path)
	return string(data), err
}

// Namespace inode numbers are local to a running kernel. Scope numeric IDs
// by both boot and user namespace. If procfs is unavailable, omit principals.
// Called on the same OS thread as the associated stat calls.
func localAuthority() string {
	ns, err := localNamespace("/proc/thread-self/ns/user")
	if err != nil || ns == "" {
		return ""
	}
	if boot := localBootID.load("/proc/sys/kernel/random/boot_id"); boot != "" {
		return "linux:" + boot + "/" + ns
	}
	return ""
}

// A user namespace normally looks like "user:[4026531837]". Keep the
// common read buffer on the stack. Let os retry interrupted reads and
// handle longer targets without accepting a truncated identifier.
func localNamespace(path string) (string, error) {
	var buf [64]byte
	n, err := unix.Readlink(path, buf[:])
	if err == unix.EINTR || n == len(buf) {
		return os.Readlink(path)
	}
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

// statx carries 64-bit seconds on every architecture. Some syscall filters
// disable it while permitting the older stat calls.
func localStat(dir *os.File, name string) (unix.Statx_t, error) {
	defer runtime.KeepAlive(dir)
	fd := int(dir.Fd())
	var st unix.Statx_t
	err := unix.Statx(fd, name, localStatFlags(name)|unix.AT_NO_AUTOMOUNT, unix.STATX_BASIC_STATS, &st)
	if !statUnavailable(err) {
		return st, err
	}

	return localLegacyStat(fd, name)
}

func localStatFlags(name string) int {
	if name == "" {
		return unix.AT_SYMLINK_NOFOLLOW | unix.AT_EMPTY_PATH
	}
	return unix.AT_SYMLINK_NOFOLLOW
}

func statUnavailable(err error) bool {
	return err == unix.ENOSYS || err == unix.EPERM || err == unix.EACCES
}

func localLegacyStat(fd int, name string) (unix.Statx_t, error) {
	// Use the same timestamp precision for a pinned file and a directory
	// entry. Under s390x emulation, fstat can drop the nanoseconds.
	var legacy unix.Stat_t
	err := unix.Fstatat(fd, name, &legacy, localStatFlags(name))
	if name == "" && statUnavailable(err) {
		err = unix.Fstat(fd, &legacy)
	}
	if err != nil {
		return unix.Statx_t{}, err
	}
	st := unix.Statx_t{
		Mask: unix.STATX_TYPE | unix.STATX_MODE | unix.STATX_SIZE | unix.STATX_UID | unix.STATX_GID,
		Mode: uint16(legacy.Mode), Size: uint64(legacy.Size), Uid: legacy.Uid, Gid: legacy.Gid,
	}
	// A wrapped time32 value cannot be distinguished from an in-range one.
	if strconv.IntSize == 64 && legacy.Mtim.Nsec >= 0 && legacy.Mtim.Nsec < 1e9 {
		st.Mask |= unix.STATX_MTIME
		st.Mtime.Sec = int64(legacy.Mtim.Sec)
		st.Mtime.Nsec = uint32(legacy.Mtim.Nsec)
	}
	return st, nil
}
