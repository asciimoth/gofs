//go:build linux || (darwin && !ios)

package native

import (
	"errors"
	"os"
	"syscall"
)

// @ requires f != nil
// @ ensures err != nil ==> failure != nil
func joinLocalClose(err error, f *os.File) (failure error) {
	if closeErr := f.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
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
