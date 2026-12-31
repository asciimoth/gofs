//go:build !ios

package native

import (
	"context"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// Each collision restarts at the original root. The only retry signal is
// a raw EEXIST from an exclusive insertion. A release error replaces that
// signal with a diagnostic, so an uncertain operation is never replayed.
//
// @ requires ctx != nil && root != nil && os.Initialized(root) && localSentinels() && len(p.value) > 0
// @ requires validFlags(o) && validSecurity(o.Security)
// @ ensures err == nil ==> result != nil
// @ ensures err != nil ==> result == nil
// @ ensures err == nil ==> p.value != "/"
func acquireLocalStream(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions) (result *os.File, err error) {
	// @ share result, err
	effect := gofs.EffectNone // @ addressable: effect
	defer finishLocalStream(root, &result, &err, p, &effect)
	result, effect, err = darwinSelectStream(ctx, root, p, o)
	return result, err
}

// @ requires ctx != nil && root != nil && os.Initialized(root) && localSentinels() && len(p.value) > 0
// @ requires validFlags(o) && validSecurity(o.Security)
// @ ensures (err == nil) == (result != nil)
// @ ensures err == nil ==> p.value != "/"
// @ ensures err == nil && (o.Exclusive || o.Truncate) ==> effect == EffectApplied
func darwinSelectStream(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions) (result *os.File, effect gofs.Effect, err error) {
	if p.IsRoot() {
		if o.Exclusive {
			return nil, gofs.EffectNone, gofs.ErrExist
		}
		return nil, gofs.EffectNone, gofs.ErrIsDir
	}
	// @ invariant 0 <= i && i <= localOpenAttempts && os.Initialized(root)
	for i := 0; i < localOpenAttempts; i++ {
		if canceled := ctx.Err(); canceled != nil {
			return nil, gofs.EffectNone, backend.ContextError(ctx, "Open", p, canceled)
		}
		result, effect, err = darwinAttempt(ctx, root, p, o)
		if err != syscall.EEXIST {
			return result, effect, err
		}
		if o.Exclusive {
			return nil, gofs.EffectNone, &gofs.OpError{Op: "Open", Path: p, Stage: "insert", Code: gofs.ErrExist, Effect: gofs.EffectNone, Err: err}
		}
	}
	return nil, gofs.EffectNone, &gofs.OpError{Op: "Open", Path: p, Stage: "insert", Code: gofs.ErrConflict, Effect: gofs.EffectNone, Err: syscall.EEXIST}
}

// @ requires ctx != nil && root != nil && localSentinels()
// @ preserves os.Initialized(root)
// @ requires validFlags(o) && validSecurity(o.Security)
// @ ensures (err == nil) == (result != nil)
// @ ensures err == syscall.EEXIST ==> effect == EffectNone
// @ ensures err == nil && (o.Exclusive || o.Truncate) ==> effect == EffectApplied
func darwinAttempt(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions) (result *os.File, effect gofs.Effect, err error) {
	// @ share result, err
	parent, name, err := changeParent(ctx, root, "Open", p)
	if err != nil {
		return nil, gofs.EffectNone, err
	}
	result, effect, err = darwinSelect(ctx, parent, p, name, o)
	if parent != root {
		finishLocal(parent, &result, &err, "Open", p, effect)
	}
	return result, effect, err
}

// Stat first even for exclusive creation. It establishes occupancy before
// unsupported policy checks. O_EXCL alone claims a vacant slot.
//
// @ requires ctx != nil && parent != nil && len(name) < localPathMax && localSentinels()
// @ requires validFlags(o) && validSecurity(o.Security)
// @ ensures (err == nil) == (result != nil)
// @ ensures err == syscall.EEXIST ==> effect == EffectNone
// @ ensures err == nil && (o.Exclusive || o.Truncate) ==> effect == EffectApplied
func darwinSelect(ctx context.Context, parent *os.File, p gofs.Path, name string, o gofs.OpenOptions) (result *os.File, effect gofs.Effect, err error) {
	info, err := statLocalOnThread(parent, name, &localIDs{})
	if err == nil {
		if o.Exclusive {
			return nil, gofs.EffectNone, gofs.ErrExist
		}
		if err := darwinRegular(info); err != nil {
			return nil, gofs.EffectNone, localFailure("Open", p, "type", err, gofs.EffectNone)
		}
		if canceled := ctx.Err(); canceled != nil {
			return nil, gofs.EffectNone, backend.ContextError(ctx, "Open", p, canceled)
		}
		fd, err := darwinStream(parent, name, o, false, 0)
		if err != nil {
			return nil, gofs.EffectNone, darwinLookup("Open", p, "open existing", err)
		}
		fd, err = darwinVerify(ctx, p, fd, o, localSetBlocking)
		if err != nil {
			return nil, gofs.EffectNone, err
		}
		if o.Truncate {
			return fd, gofs.EffectApplied, nil
		}
		return fd, gofs.EffectNone, nil
	}
	if err != syscall.ENOENT || !o.Create {
		return nil, gofs.EffectNone, darwinLookup("Open", p, "lookup", err)
	}
	if err := localModeSupport(parent, o.Security); err != nil {
		return nil, gofs.EffectNone, localCapabilityFailure("Open", p, "creation policy", err)
	}
	if err := darwinStorage(parent, o); err != nil {
		return nil, gofs.EffectNone, localCapabilityFailure("Open", p, "storage", err)
	}
	if canceled := ctx.Err(); canceled != nil {
		return nil, gofs.EffectNone, backend.ContextError(ctx, "Open", p, canceled)
	}
	fd, err := darwinStream(parent, name, o, true, uint32(localCreateMode(o.Security)))
	if err == nil {
		return fd, gofs.EffectApplied, nil
	}
	effect, err = darwinInsertFailure(p, err)
	return nil, effect, err
}

// A provider can fail stream acquisition after publishing the name.
// Only a confirmed collision permits another selection attempt.
//
// @ requires cause != nil
// @ ensures err != nil
// @ ensures (err == syscall.EEXIST) == (cause == syscall.EEXIST)
// @ ensures err == syscall.EEXIST ==> effect == EffectNone
// @ ensures effect == EffectUnknown || effect == EffectNone
func darwinInsertFailure(p gofs.Path, cause error) (effect gofs.Effect, err error) {
	switch cause {
	case syscall.EEXIST:
		return gofs.EffectNone, cause
	case syscall.ENAMETOOLONG, syscall.EILSEQ, syscall.EROFS:
		return gofs.EffectNone, darwinLookup("Open", p, "insert", cause)
	}
	failure := localFailure("Open", p, "insert", cause, gofs.EffectUnknown)
	if cause == syscall.EPERM || cause == syscall.EACCES {
		failure.Code = gofs.ErrPermission
	}
	return gofs.EffectUnknown, failure
}

// @ requires localSentinels()
// @ ensures (err == nil) == (info.Kind == KindFile)
func darwinRegular(info gofs.Info) (err error) {
	switch info.Kind {
	case gofs.KindFile:
		return nil
	case gofs.KindDirectory:
		return gofs.ErrIsDir
	case gofs.KindSymlink:
		return gofs.ErrSymlink
	default:
		return gofs.ErrNotSupported
	}
}

// An intervening substitution may select another regular file or briefly
// open a device. Never read, write or truncate before verifying this fd.
//
// @ requires ctx != nil && fd != nil && localSentinels()
// @ requires blocking != nil && blocking implements localSetBlocking
// @ ensures (err == nil) == (result != nil)
// @ ensures err == nil ==> result == fd
func darwinVerify(ctx context.Context, p gofs.Path, fd *os.File, o gofs.OpenOptions, blocking func(*os.File) error) (result *os.File, err error) {
	info, err := statLocalOnThread(fd, "", &localIDs{})
	if err == nil {
		err = darwinRegular(info)
	}
	if err != nil {
		return nil, localFailure("Open", p, "verify", joinLocalClose(err, fd), gofs.EffectNone)
	}
	/*@ requires fd != nil && blocking != nil && blocking implements localSetBlocking
	outline ( @*/
	err = blocking(fd) /*@ as localSetBlocking @*/
	/*@ ) @*/
	if err != nil {
		return nil, localFailure("Open", p, "restore blocking mode", joinLocalClose(err, fd), gofs.EffectNone)
	}
	if err := darwinStorage(fd, o); err != nil {
		return nil, localCapabilityFailure("Open", p, "storage", joinLocalClose(err, fd))
	}
	// @ assert info.Kind == KindFile
	return admitLocal(ctx, fd, p, o)
}
