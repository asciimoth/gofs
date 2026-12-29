package native

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

/*@ import "math" @*/

// @ requires len(root) <= maxPathLen
// @ ensures err == nil ==> root == "" || canonicalPath(root) || (len(root) > 2 && byteIs(root, len(root)-1, '/') && canonicalPath(root[:len(root)-1]))
// @ ensures err != nil ==> view == nil
// @ ensures err == nil ==> view != nil && view.viewState()

// OpenLocal binds a view to a host directory. An empty root selects the
// filesystem root, equivalent to "/" on Linux. A nonempty root must be a
// canonical absolute path with at most one trailing slash. OpenLocal rejects
// symlinks in the host path. The view owns a directory descriptor.
// Linux 5.6 or newer with scoped openat2 is required.
//
// The view restricts path traversal and trusts the host filesystem. A
// mount beneath root is reachable, and a hard link can name a file that
// also has names outside root. A faulty filesystem can defeat confinement.
//
// The filesystem must honor the Linux operations used by each call.
// Streams require regular files and independent open descriptions. Linux
// prefers OPENAT2_REGULAR, then reopening a pinned file through procfs.
// If gofs cannot clone the descriptor directory into a private mount, the
// host must keep mounts under /proc/thread-self/fd stable during the reopen.
// If reopening is also unavailable, gofs checks the type before and after
// a scoped nonblocking open. It can select a replacement regular file. A
// substituted FIFO or device can briefly open and cause side effects.
// Prevent such substitutions if even opening a special file is unacceptable.
//
// Creating a file requires atomic O_CREAT|O_EXCL and any requested access
// restrictions at insertion. Append needs O_APPEND placement at EOF.
// Coherent needs live visibility of completed writes and truncations across
// participating handles. Size needs an authoritative length and declines
// known pseudo-filesystems such as procfs. OpenLocal does not test the
// storage guarantees of a mount.
//
// Mkdir, Remove, CreateSymlink and Rename act on pinned parents. Concurrent
// moves can carry these parents outside the view before the change. Default
// rename between distinct paths requires RENAME_NOREPLACE. Rename with
// identical paths or replacement enabled needs faccessat2 for parent access.
// An identical-path rename refuses an active mount point.
// Chmod requires fchmodat2 with empty-path support. Chown accepts canonical
// UID and GID principals from the current authority. SetModTime uses host
// precision.
//
// Create accepts nested paths under existing directories. It resolves the
// full path from the view root at creation. A concurrent rename during the
// syscall can move a parent outside the view before the file is created.
// Prevent such moves when confinement at creation is required. Use [gofs.FS.Sub]
// to target a particular directory even if it moves.
func OpenLocal(root string, opts LocalOptions) (view gofs.FS, err error) {
	name := root
	if root == "" {
		name = "/"
	} else if len(root) > 2 {
		// Keep "/" intact and reject "//" as a repeated separator.
		last := len(root) - 1
		if root[last] == '/' {
			name = root[:last]
		}
	}
	p, err := gofs.ParsePath(name)
	if err != nil {
		return nil, err
	}
	return openLocalPath(p)
}

// @ preserves dir != nil ==> acc(dir, _)
// @ ensures err != nil ==> view == nil
// @ ensures err == nil ==> dir != nil && *dir != os.File{} && view != nil && view.viewState()

// OpenLocalFromFile binds a view to the directory held by dir, including
// an O_PATH directory. Binding requires search permission on the directory.
// It never resolves dir.Name() or advances dir's position. Each OpenDir
// has its own position.
//
// The caller retains dir on success and failure and may close it independently
// of the view. If a concurrent Close wins the race to acquire the descriptor,
// construction fails with ErrClosed.
//
// Closing the temporary duplicate of an ordinary directory can release
// process-owned POSIX record locks on that directory, even on failure.
// This does not affect open file description locks.
//
// The same Linux requirements and confinement limits as [OpenLocal] apply.
// A nil or zero-value file gives ErrInvalidOptions, a closed file gives
// ErrClosed, and a non-directory gives ErrNotDir.
func OpenLocalFromFile(dir *os.File, opts LocalOptions) (view gofs.FS, err error) {
	// @ establishLocalSentinels()
	// SyscallConn accepts a zero File, but Control would dereference
	// its uninitialized descriptor state.
	if dir == nil || *dir == (os.File{}) {
		return nil, gofs.ErrInvalidOptions
	}
	base, err := checkedLocalFD(linuxBorrow(dir))
	if err != nil {
		return nil, linuxFailure("OpenLocalFromFile", gofs.Root(), "duplicate", err, gofs.EffectNone)
	}
	fd, err := bindLocalBase(base, "OpenLocalFromFile", gofs.Root(), linuxOpenat2)
	if err != nil {
		return nil, err
	}
	return newLocalView(fd), nil
}

// @ preserves dir != nil && acc(dir, _) && *dir != os.File{}
// @ ensures file != nil ==> os.Initialized(file)
func linuxBorrow(dir *os.File) (file *os.File, err error) {
	conn, err := dir.SyscallConn()
	if err != nil {
		return nil, err
	}
	fd, err := controlLocalDir(conn)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "."), nil
}

// Control exposes Go's int descriptor as a uintptr. A typed return lets
// Gobra check the conversion at the configured int width.
//
// @ requires 0 <= raw && raw <= math.MaxInt
// @ ensures 0 <= fd && fd <= math.MaxInt && uintptr(fd) == raw
func localFDNumber(raw uintptr) (fd int) {
	return int(raw)
}

// Check the kind before duplicating. Closing a temporary duplicate of a
// rejected regular file would release this process's POSIX record locks.
//
// @ requires 0 <= raw && raw <= math.MaxInt
// @ ensures err == nil ==> 0 <= fd && fd <= math.MaxInt
func duplicateLocalDir(raw uintptr) (fd int, err error) {
	var st unix.Stat_t // @ addressable: st
	if err := unix.Fstat(localFDNumber(raw), &st); err != nil {
		return 0, os.NewSyscallError("fstat", err)
	}
	// @ uint32BitBounds()
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return 0, gofs.ErrNotDir
	}
	// @ assert st.Mode&unix.S_IFMT == unix.S_IFDIR
	return unix.FcntlInt(raw, unix.F_DUPFD_CLOEXEC, 0)
}
