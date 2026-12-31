package native

import (
	"context"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// @ requires os.Initialized(root)
// @ requires ctx != nil && root != nil && localSentinels() && len(p.value) > 0
// @ requires validFlags(o) && validSecurity(o.Security)
// @ requires open != nil && open implements linuxOpenat2 && reopen != nil && reopen implements linuxReopen
// @ ensures err == nil ==> result != nil
func openLocalStream(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions, open localOpenFunc, reopen localReopenFunc) (result *os.File, err error) {
	// @ share result, err
	effect := gofs.EffectNone // @ addressable: effect
	defer finishLocalStream(root, &result, &err, p, &effect)
	result, effect, err = selectLocalStream(ctx, root, p, o, open, reopen)
	return result, err
}

// Each retry starts from the same live view. Only a missing virtual entry
// can lead to creation. Truncate is never passed to the opening syscall.
//
// @ requires os.Initialized(root)
// @ requires ctx != nil && root != nil && localSentinels() && len(p.value) > 0
// @ requires validFlags(o) && validSecurity(o.Security)
// @ requires open != nil && open implements linuxOpenat2 && reopen != nil && reopen implements linuxReopen
// @ ensures err == nil ==> result != nil
func selectLocalStream(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions, open localOpenFunc, reopen localReopenFunc) (result *os.File, effect gofs.Effect, err error) {
	if p.IsRoot() {
		if o.Exclusive {
			return nil, gofs.EffectNone, gofs.ErrExist
		}
		return nil, gofs.EffectNone, gofs.ErrIsDir
	}
	// Exclusive creation can inspect the parent before looking up the
	// target. Apply the full operand limit before either lookup.
	if len(linuxRelative(p)) >= syscall.PathMax {
		return nil, gofs.EffectNone, linuxLookupFailure("Open", p, "lookup", syscall.ENAMETOOLONG)
	}
	flags := streamFlags(o)
	var last error
	// @ invariant 0 <= attempt && attempt <= localOpenAttempts
	// @ invariant os.Initialized(root)
	// @ invariant attempt > 0 ==> last != nil
	for attempt := 0; attempt < localOpenAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, gofs.EffectNone, backend.ContextError(ctx, "Open", p, err)
		}
		insert := o.Exclusive
		if !insert {
			f, err := openExistingLocal(ctx, root, p, flags, open, reopen)
			if err == nil {
				result, err = admitLocal(ctx, f, p, o)
				if err == nil && o.Truncate {
					return result, gofs.EffectApplied, nil
				}
				return result, gofs.EffectNone, err
			}
			code, _ := gofs.Classify(err)
			if err == syscall.EAGAIN || code == gofs.ErrConflict {
				last = err
			} else if _, classified := err.(*gofs.OpError); classified {
				return nil, gofs.EffectNone, err
			} else if err != syscall.ENOENT || !o.Create {
				return nil, gofs.EffectNone, linuxLookupFailure("Open", p, "lookup", err)
			} else {
				insert = true
			}
		}
		if insert {
			f, err := createLocal(ctx, root, p, o, flags, open)
			if err == nil {
				return f, gofs.EffectApplied, nil
			}
			if err == syscall.EEXIST && !o.Exclusive {
				last = &gofs.OpError{Op: "Open", Path: p, Stage: "insert", Code: gofs.ErrConflict, Effect: gofs.EffectNone, Err: err}
			} else if err == syscall.EAGAIN {
				last = err
			} else {
				return nil, gofs.EffectNone, err
			}
		}
	}
	if last == syscall.EAGAIN {
		return nil, gofs.EffectNone, linuxLookupFailure("Open", p, "retry", last)
	}
	return nil, gofs.EffectNone, last
}
