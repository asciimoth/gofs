//go:build linux || (darwin && !ios)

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
// filesystem root, equivalent to "/". A nonempty root must be a
// canonical absolute path with at most one trailing slash. OpenLocal rejects
// symlinks in the host path. The view owns a directory descriptor.
//
// The view trusts the host filesystem. Mounts and hard links can expose
// objects elsewhere on the host. Concurrent moves can carry a selected
// parent outside the view before a change. Prevent competing moves when
// confinement through completion matters. Use [gofs.FS.Sub] to retain a
// directory binding or [OpenLocalFromFile] to borrow a directory.
//
// Streams require regular files and independent open descriptions.
// Creation relies on atomic O_CREAT|O_EXCL and requested restrictions at
// insertion. Append needs O_APPEND placement at EOF. Coherent needs live
// visibility of completed writes and truncations across participating
// handles. Size needs an authoritative length. OpenLocal does not test
// these guarantees. Chown accepts canonical UID and GID principals from
// the current authority. SetModTime uses host precision.
//
// On macOS, each lookup walks single UTF-8 components with O_NOFOLLOW.
// Moves can carry all remaining steps outside the view. Binding needs
// search permission and may also require read permission without O_SEARCH.
// Append and Coherent require local storage. Creation refuses OwnerOnly
// because an inherited ACL can grant additional access. Explicit modes
// require a volume that honors ownership. Distinct no-replace renames
// require volume support for RENAME_EXCL. Within a directory the backend
// can refuse moves involving non-ASCII or case-equivalent names to avoid
// changing an alias's spelling.
//
// Linux requires version 5.6 or newer with scoped openat2. Creation uses
// the full path from the view root. Other namespace changes pin the
// parents. Distinct no-replace renames require RENAME_NOREPLACE. Identical
// paths and replacement require faccessat2. Chmod requires fchmodat2 with
// empty-path support. Size declines known pseudo-filesystems such as procfs.
//
// Linux prefers OPENAT2_REGULAR, then reopening a pinned file through
// procfs. If gofs cannot clone the descriptor directory into a private
// mount, the host must keep mounts under /proc/thread-self/fd stable
// during the reopen. When reopening is unavailable, Linux checks the type
// before and after a nonblocking open. macOS always uses these two checks.
// A replacement regular file can be selected. A substituted FIFO or device
// can briefly open and cause side effects. Prevent such substitutions if
// even opening a special file is unacceptable.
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
// an O_PATH directory on Linux. Binding requires search permission.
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
// The same platform requirements and confinement limits as [OpenLocal] apply.
// A nil or zero-value file gives ErrInvalidOptions, a closed file gives
// ErrClosed, and a non-directory gives ErrNotDir.
func OpenLocalFromFile(dir *os.File, opts LocalOptions) (view gofs.FS, err error) {
	// @ establishLocalSentinels()
	// SyscallConn accepts a zero File, but Control would dereference
	// its uninitialized descriptor state.
	if dir == nil || *dir == (os.File{}) {
		return nil, gofs.ErrInvalidOptions
	}
	base, err := checkedLocalFD(localBorrow(dir))
	if err != nil {
		return nil, localFailure("OpenLocalFromFile", gofs.Root(), "duplicate", err, gofs.EffectNone)
	}
	fd, err := bindLocalFile(base)
	if err != nil {
		return nil, err
	}
	return newLocalView(fd), nil
}

// @ preserves dir != nil && acc(dir, _) && *dir != os.File{}
// @ ensures file != nil ==> os.Initialized(file)
func localBorrow(dir *os.File) (file *os.File, err error) {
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
