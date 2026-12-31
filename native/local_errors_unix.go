//go:build linux || (darwin && !ios)

package native

import (
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Darwin distinguishes ENOTSUP from EOPNOTSUPP. Linux gives them the
// same value, so they cannot appear together in a switch case.
//
// @ ensures unsupported == (err == syscall.ENOSYS || err == syscall.ENOTSUP || err == syscall.EOPNOTSUPP)
func localUnsupported(err error) (unsupported bool) {
	return err == syscall.ENOSYS || err == syscall.ENOTSUP || err == syscall.EOPNOTSUPP
}

// A failed capability query on a descriptor precedes submission. Even
// ENOENT here says nothing about whether a virtual name is occupied.
//
// @ requires cause != nil
// @ ensures failure != nil
func localCapabilityFailure(op string, p gofs.Path, stage string, cause error) (failure *gofs.OpError) {
	failure = localFailure(op, p, stage, cause, gofs.EffectNone)
	if localUnsupported(cause) {
		failure.Code = gofs.ErrNotSupported
	}
	return failure
}

// localMutationEffect preserves uncertain writeback errors (including on
// remote mounts). A definite access refusal applies only to the unwritten
// suffix when earlier kernel writes in the same Go call already succeeded.
//
// @ requires err != nil && transferred >= 0
func localMutationEffect(err error, transferred int) gofs.Effect {
	switch fssupport.SingleCause[*gofs.OpError](err) {
	case syscall.EACCES, syscall.EPERM, syscall.EROFS:
		if transferred > 0 {
			return gofs.EffectPartial
		}
		return gofs.EffectNone
	}
	return gofs.EffectUnknown
}

// localFailure assigns a portable code only for an established outcome.
//
// @ requires cause != nil
// @ ensures failure != nil && acc(failure)
func localFailure(op string, p gofs.Path, stage string, cause error, effect gofs.Effect) (failure *gofs.OpError) {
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
