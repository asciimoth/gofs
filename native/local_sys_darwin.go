//go:build !ios

package native

import (
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// O_SEARCH is O_EXEC | O_DIRECTORY in Darwin's <sys/fcntl.h>.
const darwinSearch = 0x40000000

func darwinDirectory(dir *os.File, name string, read bool) (*os.File, error) {
	return openDarwinDirectory(dir, name, read, darwinOpenat)
}

type darwinOpenFunc func(dir *os.File, name string, flags int, mode uint32) (*os.File, error)

// An older kernel can reject the search mode. Keep all traversal flags
// on the readable retry. Any other error ends selection.
func openDarwinDirectory(dir *os.File, name string, read bool, open darwinOpenFunc) (*os.File, error) {
	const flags = unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if read {
		return open(dir, name, flags|unix.O_RDONLY, 0)
	}
	fd, err := open(dir, name, flags|darwinSearch, 0)
	if err != unix.EINVAL {
		return fd, err
	}
	fd, err = open(dir, name, flags|unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	// Reading a directory does not imply search permission. Check the
	// selected directory even if its original name has since been reused.
	if err := unix.Faccessat(int(fd.Fd()), ".", unix.X_OK, unix.AT_EACCESS); err != nil {
		return nil, joinLocalClose(err, fd)
	}
	return fd, nil
}

func darwinOpenat(dir *os.File, name string, flags int, mode uint32) (*os.File, error) {
	base := unix.AT_FDCWD
	if dir != nil {
		base = int(dir.Fd())
	}
	n, err := unix.Openat(base, name, flags, mode)
	runtime.KeepAlive(dir)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(n), "<local>"), nil
}

func darwinStat(dir *os.File, name string) (unix.Stat_t, error) {
	defer runtime.KeepAlive(dir)
	var st unix.Stat_t
	var err error
	if name == "" {
		err = unix.Fstat(int(dir.Fd()), &st)
	} else {
		err = unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	}
	return st, err
}

func darwinMount(fd *os.File) (uint32, error) {
	defer runtime.KeepAlive(fd)
	var st unix.Statfs_t
	err := unix.Fstatfs(int(fd.Fd()), &st)
	return st.Flags, err
}

// The portable stream contract assumes authoritative st_size on regular
// storage. No extra filesystem query is needed for the descriptor stat.
func localSizeSupport(fd *os.File) error { return nil }

func readBootID(name string) (string, error) {
	return unix.Sysctl(name)
}

func localAuthority() string {
	if boot := localBootID.load("kern.bootsessionuuid"); boot != "" {
		return "darwin:" + boot
	}
	return ""
}

func localChmod(dir *os.File, name string, mode uint32) error {
	defer runtime.KeepAlive(dir)
	if name == "" {
		return unix.Fchmod(int(dir.Fd()), mode)
	}
	return unix.Fchmodat(int(dir.Fd()), name, mode, unix.AT_SYMLINK_NOFOLLOW)
}

func localChown(dir *os.File, name string, owner, group gofs.OptionalPrincipal) error {
	defer runtime.KeepAlive(dir)
	authority := localAuthority()
	uid, ok := parseLocalID(owner, authority, "unix-uid")
	gid, valid := parseLocalID(group, authority, "unix-gid")
	if authority == "" || !ok || !valid {
		return gofs.ErrNotSupported
	}
	if name == "" {
		return unix.Fchown(int(dir.Fd()), uid, gid)
	}
	return unix.Fchownat(int(dir.Fd()), name, uid, gid, unix.AT_SYMLINK_NOFOLLOW)
}

// x/sys/unix has the Darwin syscall numbers and structs but lacks Go
// wrappers for descriptor-relative attribute lists. Request exactly the
// modification time, leaving concurrent access-time updates intact.
func localSetTime(dir *os.File, name string, t time.Time) error {
	defer runtime.KeepAlive(dir)
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Commonattr: unix.ATTR_CMN_MODTIME}
	ts := unix.Timespec{Sec: t.Unix(), Nsec: int64(t.Nanosecond())}
	var errno syscall.Errno
	if name == "" {
		_, _, errno = syscall.Syscall6(unix.SYS_FSETATTRLIST, dir.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&ts)), unsafe.Sizeof(ts), 0, 0)
	} else {
		path, err := unix.BytePtrFromString(name)
		if err != nil {
			return err
		}
		_, _, errno = syscall.Syscall6(unix.SYS_SETATTRLISTAT, dir.Fd(), uintptr(unsafe.Pointer(path)), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&ts)), unsafe.Sizeof(ts), unix.FSOPT_NOFOLLOW)
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// fgetattrlist packs a uint32 length followed by vol_capabilities_attr_t.
// Use the bound parent itself so a move cannot redirect the volume query.
func darwinCheckExclusive(dir *os.File) error {
	defer runtime.KeepAlive(dir)
	attrs := unix.Attrlist{Bitmapcount: unix.ATTR_BIT_MAP_COUNT, Volattr: unix.ATTR_VOL_INFO | unix.ATTR_VOL_CAPABILITIES}
	var reply struct {
		Length              uint32
		Capabilities, Valid [4]uint32
	}
	_, _, errno := syscall.Syscall6(unix.SYS_FGETATTRLIST, dir.Fd(), uintptr(unsafe.Pointer(&attrs)), uintptr(unsafe.Pointer(&reply)), unsafe.Sizeof(reply), 0, 0)
	if errno != 0 {
		return errno
	}
	if uintptr(reply.Length) != unsafe.Sizeof(reply) || !darwinCanExclude(reply.Valid[1], reply.Capabilities[1]) {
		return gofs.ErrNotSupported
	}
	return nil
}

func darwinRename(from *os.File, oldName string, to *os.File, newName string, replace bool) error {
	defer runtime.KeepAlive(from)
	defer runtime.KeepAlive(to)
	if replace {
		return unix.Renameat(int(from.Fd()), oldName, int(to.Fd()), newName)
	}
	return unix.RenameatxNp(int(from.Fd()), oldName, int(to.Fd()), newName, unix.RENAME_EXCL)
}

func darwinRenameAccess(parent *os.File, name string) error {
	defer runtime.KeepAlive(parent)
	if err := unix.Faccessat(int(parent.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
		return err
	}
	const deleteOK = 1 << 12 // _DELETE_OK, sys/unistd.h
	return unix.Faccessat(int(parent.Fd()), name, deleteOK, unix.AT_EACCESS|unix.AT_SYMLINK_NOFOLLOW)
}

func darwinStream(dir *os.File, name string, o gofs.OpenOptions, insert bool, mode uint32) (*os.File, error) {
	flags := localAccessFlags(o) | unix.O_NOFOLLOW | unix.O_CLOEXEC
	if insert {
		flags |= unix.O_CREAT | unix.O_EXCL
	} else {
		flags |= unix.O_NONBLOCK
	}
	return darwinOpenat(dir, name, flags, mode)
}

func localOwnershipSupport(dir *os.File) error {
	flags, err := darwinMount(dir)
	if err != nil {
		return err
	}
	if flags&unix.MNT_IGNORE_OWNERSHIP != 0 {
		return gofs.ErrNotSupported
	}
	return nil
}

// A mutable inheritable ACL cannot be ruled out at the instant of
// creation. Explicit POSIX modes describe the mode bits alone.
func localModeSupport(dir *os.File, s gofs.CreateSecurity) error {
	if s.Owner.Set || s.Group.Set || s.Access == gofs.OwnerOnly {
		return gofs.ErrNotSupported
	}
	if s.Perm.Set {
		return localOwnershipSupport(dir)
	}
	return nil
}

// Require native local append and visibility semantics on the selected
// store. A network client may emulate append or serve stale cached data.
func darwinStorage(fd *os.File, o gofs.OpenOptions) error {
	if !o.Append && !o.Coherent {
		return nil
	}
	flags, err := darwinMount(fd)
	if err != nil {
		return err
	}
	if flags&unix.MNT_LOCAL == 0 {
		return gofs.ErrNotSupported
	}
	return nil
}
