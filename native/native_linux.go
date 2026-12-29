package native

import (
	"errors"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires dir != nil
// @ preserves os.Initialized(dir)
// @ ensures fd != nil ==> os.Initialized(fd)
func linuxOpenat2(dir *os.File, name string, flags uint64, mode uint32) (fd *os.File, err error) {
	// openat2 needs room for the terminating NUL. Check before x/sys
	// allocates a second copy of a caller-sized path for the syscall.
	if len(name) == 0 {
		return nil, gofs.ErrInvalidPath
	}
	if len(name) >= syscall.PathMax {
		return nil, syscall.ENAMETOOLONG
	}
	return rawLinuxOpenat2(dir, name, flags, mode)
}

// @ requires open != nil && open implements linuxOpenat2
// @ ensures err == nil ==> result != nil && os.Initialized(result)
// @ ensures err != nil ==> result == nil
func bindLocal(p gofs.Path, open localOpenFunc) (result *os.File, err error) {
	base, err := os.OpenFile("/", linuxSubFlags, 0)
	if err != nil {
		return nil, linuxFailure("OpenLocal", p, "bootstrap", err, gofs.EffectNone)
	}
	return bindLocalBase(base, "OpenLocal", p, open)
}

// bindLocalBase consumes the bootstrap descriptor. For a supplied file the
// scoped directory probe itself becomes the root, with a fresh description.
//
// @ requires base != nil && open != nil && open implements linuxOpenat2
// @ requires os.Initialized(base)
// @ ensures err == nil ==> result != nil
// @ ensures err == nil ==> os.Initialized(result)
// @ ensures err != nil ==> result == nil
func bindLocalBase(base *os.File, op string, p gofs.Path, open localOpenFunc) (result *os.File, err error) {
	// @ share result, err
	defer finishLocal(base, &result, &err, op, p, gofs.EffectNone)
	probe, err := openLocalFD(open, base, ".", linuxSubFlags, 0)
	if err != nil {
		// Both constructors have already established that base is a
		// directory. An unexpected ENOTDIR here cannot establish that
		// the caller supplied a non-directory.
		code := linuxFailure(op, p, "probe", err, gofs.EffectNone)
		if err == syscall.ENOSYS || err == syscall.EINVAL {
			code.Code = gofs.ErrNotSupported
		}
		return nil, code
	}
	if p.IsRoot() {
		return probe, nil
	}
	if err := probe.Close(); err != nil {
		return nil, linuxFailure(op, p, "release probe", err, gofs.EffectNone)
	}
	result, err = openLocalFD(open, base, linuxRelative(p), linuxSubFlags, 0)
	if err != nil {
		return nil, linuxLookupFailure(op, p, "lookup", err)
	}
	return result, nil
}

// A filesystem's directory open can fail after the resolver found the entry.
// Confirm traversal errors using a metadata-only lookup from the same root.
//
// @ requires root != nil && open != nil && open implements linuxOpenat2
// @ requires os.Initialized(root)
// @ ensures err == nil ==> result != nil
func openLocalDirectory(root *os.File, p gofs.Path, open localOpenFunc) (result *os.File, err error) {
	// @ share result, err
	defer finishLocal(root, &result, &err, "OpenDir", p, gofs.EffectNone)
	name := linuxRelative(p)
	f, err := openLocalFD(open, root, name, linuxReadDirFlags, 0)
	if err == nil {
		return f, nil
	}
	switch err {
	case syscall.ENAMETOOLONG:
		return nil, linuxLookupFailure("OpenDir", p, "lookup", err)
	case syscall.ENOENT, syscall.ENOTDIR, syscall.ELOOP, syscall.EXDEV:
		pin, lookupErr := openLocalFD(open, root, name, linuxSubFlags, 0)
		if fssupport.SameError(lookupErr, err) {
			return nil, linuxLookupFailure("OpenDir", p, "lookup", err)
		}
		if lookupErr == nil {
			err = joinLocalClose(err, pin)
		} else {
			err = errors.Join(err, lookupErr)
		}
	}
	return nil, linuxFailure("OpenDir", p, "open directory", err, gofs.EffectNone)
}

// @ requires f != nil
// @ ensures err != nil ==> failure != nil
func joinLocalClose(err error, f *os.File) (failure error) {
	if closeErr := f.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
}

type localOpenFunc = func(*os.File, string, uint64, uint32) (*os.File, error)

// openLocalFD prevents a missing descriptor from becoming a successful acquisition.
//
// @ requires dir != nil && open != nil && open implements linuxOpenat2
// @ preserves os.Initialized(dir)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd)
func openLocalFD(open localOpenFunc, dir *os.File, name string, flags uint64, mode uint32) (fd *os.File, err error) {
	/*@ requires dir != nil && open != nil && open implements linuxOpenat2
	  preserves os.Initialized(dir)
	  ensures fd != nil ==> os.Initialized(fd)
	  outline ( @*/
	fd, err = open(dir, name, flags, mode) /*@ as linuxOpenat2 @*/
	/*@ ) @*/
	return checkedLocalFD(fd, err)
}

// checkedLocalFD takes ownership of any descriptor supplied by the callback.
// A mixed result cannot establish a lookup failure that authorizes creation.
//
// @ ensures (err == nil) == (result != nil)
// @ ensures (err == nil) == (cause == nil && fd != nil)
// @ ensures err == nil ==> result == fd
func checkedLocalFD(fd *os.File, cause error) (result *os.File, err error) {
	if cause != nil && fd != nil {
		return nil, errors.Join(cause, fd.Close())
	}
	if cause == nil && fd == nil {
		return nil, syscall.EBADF
	}
	return fd, cause
}
