package gofs

import (
	"errors"
	"os"
	"runtime"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	linuxPath         = unix.O_PATH
	linuxSubFlags     = linuxPath | syscall.O_DIRECTORY
	linuxReadDirFlags = syscall.O_DIRECTORY | syscall.O_LARGEFILE
	linuxLstatFlags   = linuxPath | syscall.O_NOFOLLOW
	// OPENAT2_REGULAR postdates our pinned x/sys version.
	linuxRegular    = 1 << 32
	linuxProbeFlags = linuxRegular | syscall.O_NOCTTY
)

func rawLinuxOpenat2(dir *os.File, name string, flags uint64, mode uint32) (*os.File, error) {
	return linuxScopedOpen(dir, name, flags, mode, 0)
}

func rawLinuxOpenSameMount(dir *os.File, name string) (*os.File, error) {
	return linuxScopedOpen(dir, name, linuxLstatFlags, 0, unix.RESOLVE_NO_XDEV)
}

func linuxScopedOpen(dir *os.File, name string, flags uint64, mode uint32, extraResolve uint64) (*os.File, error) {
	how := unix.OpenHow{Flags: flags | unix.O_CLOEXEC, Mode: uint64(mode), Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | extraResolve}
	fd, err := unix.Openat2(int(dir.Fd()), name, &how)
	runtime.KeepAlive(dir)
	if err != nil {
		return nil, err
	}
	// os.PathError prints the descriptor name verbatim. Keep raw bytes
	// out of that label. OpError supplies the quoted virtual operand.
	return os.NewFile(uintptr(fd), "<local>"), nil
}

func linuxWrongType() syscall.Errno {
	switch runtime.GOARCH {
	case "mips", "mipsle", "mips64", "mips64le":
		return 169
	}
	return 134 // EFTYPE
}

func linuxDup(dir *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	runtime.KeepAlive(dir)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "."), nil
}

func streamFlags(o OpenOptions) localStreamFlags {
	flags := syscall.O_NOCTTY | syscall.O_LARGEFILE
	switch {
	case o.Read && o.Write:
		flags |= syscall.O_RDWR
	case o.Write:
		flags |= syscall.O_WRONLY
	}
	if o.Append {
		flags |= syscall.O_APPEND
	}
	return localStreamFlags{
		regular:  uint64(flags) | linuxRegular,
		nonblock: uint64(flags | syscall.O_NONBLOCK | syscall.O_NOFOLLOW),
		create:   uint64(flags | syscall.O_CREAT | syscall.O_EXCL),
		reopen:   flags,
	}
}

func linuxSetBlocking(f *os.File) error {
	err := unix.SetNonblock(int(f.Fd()), false)
	runtime.KeepAlive(f)
	return err
}

// A directory may exceed the maximum Go slice allocation. The native cursor
// has already consumed the batch, so a failed reservation ends the scan.
func growLocalEntries(prefix []Entry, chunk int, path Path, terminal error) (entries []Entry, err error) {
	if len(prefix) == 0 {
		return make([]Entry, chunk), nil
	}
	defer func() {
		if recover() != nil {
			entries = prefix
			cause := errors.New("directory listing exceeds addressable memory")
			err = localBatchFailure(path, Name{}, "collect", cause, terminal)
		}
	}()
	entries = slices.Grow(prefix, chunk)
	return entries[:len(prefix)+chunk], nil
}
