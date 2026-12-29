package gofs

import "github.com/asciimoth/gofs/internal/fssupport"

// @ requires classifierSentinels()
// @ preserves typeOf(err) == type[*OpError] ==> acc(readableBoundary(err), _)
// @ ensures code == nil || isComparable(code)
// @ ensures effect <= EffectApplied
// @ ensures err == nil ==> code == nil && effect == EffectUnknown
// @ ensures typeOf(err) == type[*OpError] ==> (unfolding acc(readableBoundary(err), _) in
// @     boundaryResult(err.(*OpError), code, effect))

// Classify describes a failed operation. Classify(nil) returns
// (nil, EffectUnknown). Check for success before classifying an error.
// Use the code and effect for filesystem decisions. [errors.Is] can also
// match a cause such as ErrNotExist supplied by a canceling caller.
//
// Classify follows single-cause wrappers and one-child joins. The first
// OpError determines the result. A core sentinel reached through that chain
// yields its code and EffectNone. A join with multiple children needs an
// enclosing OpError to classify the call. An unrecognized leaf
// or an OpError with an uncomparable code or invalid effect yields
// (nil, EffectUnknown).
// Unwrap methods along the chain must be safe to call and form a finite,
// stable chain.
func Classify(err error) (code error, effect Effect) {
	cause := fssupport.SingleCause[*OpError](err)
	if e, ok := cause.(*OpError); ok {
		// @ unfold acc(readableBoundary(cause), _)
		if e == nil || e.Effect > EffectApplied || (e.Code != nil && !fssupport.ComparableError(e.Code)) {
			return nil, EffectUnknown
		}
		return e.Code, e.Effect
	}
	switch cause {
	case ErrInvalidPath, ErrInvalidName, ErrNameTooLong, ErrInvalidLink, ErrInvalidOptions,
		ErrNotExist, ErrExist, ErrNotDir, ErrIsDir, ErrNotEmpty, ErrNotSymlink,
		ErrSameFile, ErrSymlink, ErrSymlinkLoop, ErrEscape, ErrPermission,
		ErrNotSupported, ErrCrossDevice, ErrConflict, ErrLocked, ErrClosed:
		return cause, EffectNone
	}
	return nil, EffectUnknown
}
