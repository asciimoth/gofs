package gofs

import (
	"errors"
	"os"
	"syscall"
)

// linuxMutationEffect preserves uncertain writeback errors (including on
// remote mounts). A definite access refusal applies only to the unwritten
// suffix when earlier kernel writes in the same Go call already succeeded.
//
// @ requires err != nil && transferred >= 0
func linuxMutationEffect(err error, transferred int) Effect {
	switch singleCause(err) {
	case syscall.EACCES, syscall.EPERM, syscall.EROFS:
		if transferred > 0 {
			return EffectPartial
		}
		return EffectNone
	}
	return EffectUnknown
}

// linuxFailure assigns a portable code only for an established outcome.
//
// @ requires cause != nil
// @ ensures failure != nil && acc(failure)
func linuxFailure(op string, p Path, stage string, cause error, effect Effect) (failure *OpError) {
	var code error
	if effect == EffectNone || effect == EffectPartial {
		// A native operation can be wrapped by os.PathError. Only map its
		// single cause. A cleanup error joined to it changes the diagnosis.
		leaf := singleCause(cause)
		if effect == EffectNone {
			code, _ = Classify(leaf)
		}
		switch leaf {
		case syscall.EACCES, syscall.EPERM, syscall.EROFS:
			code = ErrPermission
		}
	}
	return &OpError{Op: op, Path: p, Stage: stage, Code: code, Effect: effect, Err: cause}
}

// Scoped selection can establish a traversal failure. An occupied slot
// requires a vacancy check, and a final directory requires a type check.
//
// @ requires cause != nil
// @ ensures result != nil
func linuxLookupFailure(op string, p Path, stage string, cause error) (result *OpError) {
	failure := linuxFailure(op, p, stage, cause, EffectNone)
	switch cause {
	case syscall.ENAMETOOLONG:
		failure.Code = ErrNameTooLong
	case syscall.ENOTDIR:
		failure.Code = ErrNotDir
	case syscall.ENOENT:
		failure.Code = ErrNotExist
	case syscall.ELOOP:
		failure.Code = ErrSymlink
	case syscall.EXDEV:
		failure.Code = ErrEscape
	}
	return failure
}

// Errors here concern the procfs facility or the selected object. In
// particular, a missing internal fd entry says nothing about the virtual name.
//
// @ requires err != nil && localSentinels()
// @ ensures result != nil
func localReopenError(p Path, err error) (result error) {
	var code error
	var pe *os.PathError // @ addressable: pe
	leaf := singleCause(err)
	switch leaf {
	case os.ErrPermission, syscall.EPERM, syscall.EACCES, syscall.EROFS:
		code = ErrPermission
	case ErrNotSupported:
		code = ErrNotSupported
	case os.ErrNotExist, syscall.ENOENT, syscall.ENOTDIR, syscall.ENOSYS, syscall.EOPNOTSUPP:
		// Only a direct error from opening /proc establishes that the
		// root is unavailable. A nested failure may concern the selected
		// file or a missing internal entry.
		if errors.As(err, &pe) {
			if pe != nil && pe.Op == "open" && pe.Path == "/proc" && sameError(pe.Err, leaf) {
				code = ErrNotSupported
			}
		} else if leaf == syscall.ENOSYS || leaf == syscall.EOPNOTSUPP {
			code = ErrNotSupported
		}
	}
	return &OpError{Op: "Open", Path: p, Stage: "reopen selected file", Code: code, Effect: EffectNone, Err: err}
}
