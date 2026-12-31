//go:build linux || (darwin && !ios)

package native

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

const localPathMax = unix.PathMax

// The boot ID is stable across views. Cache only a successful lookup so
// a transient procfs or sysctl failure cannot suppress later principals.
var localBootID bootIDCache

type bootIDCache struct{ id atomic.Pointer[string] }

func (c *bootIDCache) load(name string) string {
	if id := c.id.Load(); id != nil {
		return *id
	}
	raw, err := readBootID(name)
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(raw)
	if id != "" {
		c.id.Store(&id)
	}
	return id
}

func localDup(dir *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	runtime.KeepAlive(dir)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "."), nil
}

// Request the same access and append placement for existing and newly
// created files. Each acquisition route adds its own selection flags.
func localAccessFlags(o gofs.OpenOptions) int {
	flags := unix.O_NOCTTY
	switch {
	case o.Read && o.Write:
		flags |= unix.O_RDWR
	case o.Write:
		flags |= unix.O_WRONLY
	}
	if o.Append {
		flags |= unix.O_APPEND
	}
	return flags
}

func localSetBlocking(f *os.File) error {
	err := unix.SetNonblock(int(f.Fd()), false)
	runtime.KeepAlive(f)
	return err
}

func growLocalEntries(prefix []gofs.Entry, chunk int, path gofs.Path, terminal error) ([]gofs.Entry, error) {
	entries, err := reserveLocalEntries(prefix, chunk)
	if err != nil {
		return entries, localBatchFailure(path, gofs.Name{}, "collect", err, terminal)
	}
	return entries, nil
}

// Unlike the mutex-protected root in localDup, a caller's file can close
// concurrently. Control holds a reference through both syscalls without
// changing the original file's blocking mode.
func controlLocalDir(conn syscall.RawConn) (int, error) {
	var fd int
	var dupErr error
	if err := conn.Control(func(raw uintptr) {
		fd, dupErr = duplicateLocalDir(raw)
	}); err != nil {
		// os.File's RawControl fails before entering the callback if
		// Close won the race. Its internal error differs from os.ErrClosed.
		return 0, gofs.ErrClosed
	}
	return fd, dupErr
}

func localMkdir(dir *os.File, name string, mode gofs.Mode) error {
	defer runtime.KeepAlive(dir)
	return unix.Mkdirat(int(dir.Fd()), name, uint32(mode))
}

func localUnlink(dir *os.File, name string, directory bool) error {
	defer runtime.KeepAlive(dir)
	flags := 0
	if directory {
		flags = unix.AT_REMOVEDIR
	}
	return unix.Unlinkat(int(dir.Fd()), name, flags)
}

// The single-path helpers already describe this Rename. Lift their stage
// and cause into the two-path diagnostic without unwrapping a caller's
// cancellation cause or a join containing an independent close failure.
func localRenameDetails(src, dst gofs.Path, err error) (string, error) {
	e, ok := err.(*gofs.OpError)
	if !ok || e == nil || e.Op != "Rename" {
		return "", err
	}
	if src != dst && e.Path == dst {
		return "destination " + e.Stage, e.Err
	}
	return e.Stage, e.Err
}

func localSymlink(dir *os.File, name, text string) error {
	defer runtime.KeepAlive(dir)
	return unix.Symlinkat(text, int(dir.Fd()), name)
}

// The kernel takes 32-bit unsigned IDs, even on 32-bit architectures where
// the syscall wrapper's int is signed. All ones means leave unchanged.
func parseLocalID(p gofs.OptionalPrincipal, authority, scheme string) (int, bool) {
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

func localReadlink(fd *os.File, name string, buf []byte) (int, error) {
	defer runtime.KeepAlive(fd)
	return unix.Readlinkat(int(fd.Fd()), name, buf)
}
