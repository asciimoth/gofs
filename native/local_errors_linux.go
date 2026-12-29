package native

import (
	"errors"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// linuxMutationEffect preserves uncertain writeback errors (including on
// remote mounts). A definite access refusal applies only to the unwritten
// suffix when earlier kernel writes in the same Go call already succeeded.
//
// @ requires err != nil && transferred >= 0
func linuxMutationEffect(err error, transferred int) gofs.Effect {
	switch fssupport.SingleCause[*gofs.OpError](err) {
	case syscall.EACCES, syscall.EPERM, syscall.EROFS:
		if transferred > 0 {
			return gofs.EffectPartial
		}
		return gofs.EffectNone
	}
	return gofs.EffectUnknown
}

// linuxFailure assigns a portable code only for an established outcome.
//
// @ requires cause != nil
// @ ensures failure != nil && acc(failure)
func linuxFailure(op string, p gofs.Path, stage string, cause error, effect gofs.Effect) (failure *gofs.OpError) {
	var code error
	if effect == gofs.EffectNone || effect == gofs.EffectPartial {
		// A native operation can be wrapped by os.PathError. Only map its
		// single cause. A cleanup error joined to it changes the diagnosis.
		leaf := fssupport.SingleCause[*gofs.OpError](cause)
		if effect == gofs.EffectNone {
			code, _ = gofs.Classify(leaf)
		}
		switch leaf {
		case syscall.EACCES, syscall.EPERM, syscall.EROFS:
			code = gofs.ErrPermission
		}
	}
	return &gofs.OpError{Op: op, Path: p, Stage: stage, Code: code, Effect: effect, Err: cause}
}

// Scoped selection can establish a traversal failure. An occupied slot
// requires a vacancy check, and a final directory requires a type check.
//
// @ requires cause != nil
// @ ensures result != nil
func linuxLookupFailure(op string, p gofs.Path, stage string, cause error) (result *gofs.OpError) {
	failure := linuxFailure(op, p, stage, cause, gofs.EffectNone)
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
