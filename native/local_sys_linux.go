package native

import (
	"os"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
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

func streamFlags(o gofs.OpenOptions) localStreamFlags {
	flags := localAccessFlags(o) | unix.O_LARGEFILE
	return localStreamFlags{
		regular:  uint64(flags) | linuxRegular,
		nonblock: uint64(flags | syscall.O_NONBLOCK | syscall.O_NOFOLLOW),
		create:   uint64(flags | syscall.O_CREAT | syscall.O_EXCL),
		reopen:   flags,
	}
}
