package native

import (
	"errors"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Scoped selection can establish a traversal failure. An occupied slot
// requires a vacancy check, and a final directory requires a type check.
//
// @ requires cause != nil
// @ ensures result != nil
func linuxLookupFailure(op string, p gofs.Path, stage string, cause error) (result *gofs.OpError) {
	failure := localFailure(op, p, stage, cause, gofs.EffectNone)
	switch cause {
	case syscall.ENAMETOOLONG:
		failure.Code = gofs.ErrNameTooLong
	case syscall.ENOTDIR:
		failure.Code = gofs.ErrNotDir
	case syscall.ENOENT:
		failure.Code = gofs.ErrNotExist
	case syscall.ELOOP:
		failure.Code = gofs.ErrSymlink
	case syscall.EXDEV:
		failure.Code = gofs.ErrEscape
	}
	return failure
}

// Errors here concern the procfs facility or the selected object. In
// particular, a missing internal fd entry says nothing about the virtual name.
//
// @ requires err != nil && localSentinels()
// @ ensures result != nil
func localReopenError(p gofs.Path, err error) (result error) {
	var code error
	var pe *os.PathError // @ addressable: pe
	leaf := fssupport.SingleCause[*gofs.OpError](err)
	switch leaf {
	case os.ErrPermission, syscall.EPERM, syscall.EACCES, syscall.EROFS:
		code = gofs.ErrPermission
	case gofs.ErrNotSupported:
		code = gofs.ErrNotSupported
	case os.ErrNotExist, syscall.ENOENT, syscall.ENOTDIR, syscall.ENOSYS, syscall.EOPNOTSUPP:
		// Only a direct error from opening /proc establishes that the
		// root is unavailable. A nested failure may concern the selected
		// file or a missing internal entry.
		if errors.As(err, &pe) {
			if pe != nil && pe.Op == "open" && pe.Path == "/proc" && fssupport.SameError(pe.Err, leaf) {
				code = gofs.ErrNotSupported
			}
		} else if leaf == syscall.ENOSYS || leaf == syscall.EOPNOTSUPP {
			code = gofs.ErrNotSupported
		}
	}
	return &gofs.OpError{Op: "Open", Path: p, Stage: "reopen selected file", Code: code, Effect: gofs.EffectNone, Err: err}
}
