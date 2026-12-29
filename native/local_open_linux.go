package native

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

type localStreamFlags struct {
	regular, nonblock, create uint64
	reopen                    int
}

type localReopenFunc = func(*os.File, int) (*os.File, error)

// Prefer kernel admission, then a pinned reopen. Only an unavailable
// reopen mechanism permits a new lookup by name after checking the pin.
//
// @ requires ctx != nil && root != nil && localSentinels() && open != nil && open implements linuxOpenat2
// @ requires reopen != nil && reopen implements linuxReopen
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> result != nil
func openExistingLocal(ctx context.Context, root *os.File, p gofs.Path, flags localStreamFlags, open localOpenFunc, reopen localReopenFunc) (result *os.File, err error) {
	// @ share result, err
	// Syscall filters can differ by thread. Use the type probe and its
	// result under the same filter, including when a lookup blocks.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	checked, err := supportsLocalRegular(root, p, open)
	if err != nil {
		return nil, err
	}
	if checked {
		return openLocalByName(root, p, flags, true, open)
	}
	pin, err := openLocalFD(open, root, linuxRelative(p), linuxLstatFlags, 0)
	if err != nil {
		return nil, err
	}
	defer finishLocal(pin, &result, &err, "Open", p, gofs.EffectNone)
	if err := checkLocalKind(pin, p, nil); err != nil {
		return nil, err
	}

	/*@ requires pin != nil && reopen != nil && reopen implements linuxReopen
	  outline ( @*/
	f, reopenErr := reopen(pin, flags.reopen) /*@ as linuxReopen @*/
	/*@ ) @*/
	fd, err := checkedLocalFD(f, reopenErr)
	if err == nil {
		return fd, nil
	}
	failure := localReopenError(p, err)
	code, _ := gofs.Classify(failure)
	if f != nil || code != gofs.ErrNotSupported {
		return nil, failure
	}
	if err := ctx.Err(); err != nil {
		return nil, backend.ContextError(ctx, "Open", p, err)
	}
	return openLocalByName(root, p, flags, false, open)
}

// The fallback can briefly open a substituted special file. Check the
// actual descriptor before clearing O_NONBLOCK or allowing any stream I/O.
//
// @ requires root != nil && localSentinels() && open != nil && open implements linuxOpenat2
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> result != nil
func openLocalByName(root *os.File, p gofs.Path, flags localStreamFlags, kernelCheck bool, open localOpenFunc) (result *os.File, err error) {
	name := linuxRelative(p)
	mode := flags.nonblock
	if kernelCheck {
		mode = flags.regular
	}
	f, streamErr := openLocalFD(open, root, name, mode, 0)
	if streamErr == nil {
		if !kernelCheck {
			if err := checkLocalKind(f, p, nil); err != nil {
				return nil, rejectLocalStream(f, p, err)
			}
			if err := linuxSetBlocking(f); err != nil {
				return nil, linuxFailure("Open", p, "restore blocking mode", joinLocalClose(err, f), gofs.EffectNone)
			}
		}
		return f, nil
	}
	// O_NONBLOCK can also cause EAGAIN after lookup.
	if kernelCheck && streamErr == syscall.EAGAIN {
		return nil, streamErr
	}
	switch streamErr {
	case syscall.ENAMETOOLONG:
		return nil, linuxLookupFailure("Open", p, "lookup", streamErr)
	case linuxWrongType(), syscall.ENOENT, syscall.ENOTDIR, syscall.EISDIR, syscall.ELOOP, syscall.EXDEV, syscall.ENXIO:
		// Confirm a path or type error through a literal selection.
	default:
		return nil, linuxFailure("Open", p, "open existing file", streamErr, gofs.EffectNone)
	}
	pin, err := openLocalFD(open, root, name, linuxLstatFlags, 0)
	if err != nil {
		switch {
		case err == syscall.EAGAIN:
			return nil, err
		case err == syscall.ENOENT && (streamErr == syscall.ENOENT || streamErr == linuxWrongType()):
			// Only a confirmed vacancy can lead to creation.
			return nil, err
		case fssupport.SameError(err, streamErr):
			// Record the pre-mutation failure before releasing the pin.
			return nil, linuxLookupFailure("Open", p, "lookup", err)
		default:
			return nil, linuxFailure("Open", p, "confirm lookup", errors.Join(streamErr, err), gofs.EffectNone)
		}
	}
	return nil, rejectLocalStream(pin, p, checkLocalKind(pin, p, streamErr))
}

// @ requires f != nil && err != nil
// @ ensures failure != nil
func rejectLocalStream(f *os.File, p gofs.Path, err error) (failure error) {
	if closeErr := f.Close(); closeErr != nil {
		return linuxFailure("Open", p, "release", errors.Join(err, closeErr), gofs.EffectNone)
	}
	return err
}

// A later lookup can select a replacement. Require the observed kind to
// explain a stream failure before assigning a portable type error.
//
// @ requires f != nil && localSentinels()
// @ ensures streamErr != nil ==> err != nil
func checkLocalKind(f *os.File, p gofs.Path, streamErr error) (err error) {
	// Use the same native type check as Lstat. Go's FileMode alone
	// cannot distinguish missing type bits from a regular file.
	info, err := statLocalOnThread(f, "", &localIDs{})
	if err != nil {
		if streamErr != nil {
			err = errors.Join(streamErr, err)
		}
		return linuxFailure("Open", p, "stat selected file", err, gofs.EffectNone)
	}
	mismatch := streamErr == linuxWrongType()
	confirmed := (streamErr == syscall.EISDIR && info.IsDir()) || (streamErr == syscall.ELOOP && info.IsSymlink()) ||
		(streamErr == syscall.ENXIO && info.Kind == gofs.KindOther)
	if streamErr != nil && !mismatch && !confirmed {
		return linuxFailure("Open", p, "open existing file", streamErr, gofs.EffectNone)
	}
	var code error
	switch {
	case info.IsDir():
		code = gofs.ErrIsDir
	case info.IsSymlink():
		code = gofs.ErrSymlink
	case !info.IsRegular():
		code = gofs.ErrNotSupported
	case mismatch:
		code = gofs.ErrConflict
	default:
		return nil
	}
	return &gofs.OpError{Op: "Open", Path: p, Stage: "type", Code: code, Effect: gofs.EffectNone, Err: streamErr}
}

// Early kernels may ignore the high flag bits. Only the documented mismatch
// on a known directory establishes support. If the probe is denied, try
// pinned-file admission, which checks access on the selected file.
//
// @ requires root != nil && open != nil && open implements linuxOpenat2
// @ preserves os.Initialized(root)
func supportsLocalRegular(root *os.File, p gofs.Path, open localOpenFunc) (bool, error) {
	probe, err := openLocalFD(open, root, ".", linuxProbeFlags, 0)
	if err == nil {
		if err := probe.Close(); err != nil {
			return false, linuxFailure("Open", p, "release type probe", err, gofs.EffectNone)
		}
		return false, nil
	}
	switch err {
	case linuxWrongType():
		return true, nil
	case syscall.EINVAL, syscall.EACCES, syscall.EPERM:
		return false, nil
	case syscall.EAGAIN:
		return false, err
	default:
		return false, linuxFailure("Open", p, "type probe", err, gofs.EffectNone)
	}
}

// @ requires ctx != nil && root != nil && localSentinels() && validSecurity(o.Security)
// @ preserves os.Initialized(root)
// @ requires open != nil && open implements linuxOpenat2
// @ ensures err == nil ==> result != nil
func createLocal(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions, flags localStreamFlags, open localOpenFunc) (result *os.File, err error) {
	// Diagnose missing or invalid ancestors before a possibly mutating call.
	// Use the full path from root for insertion so a rename between these
	// calls cannot redirect creation through a stale parent descriptor.
	// @ goStringLength(p.value)
	parent := p.Parent()
	if !parent.IsRoot() {
		d, err := openLocalFD(open, root, linuxRelative(parent), linuxSubFlags, 0)
		if err == syscall.EAGAIN {
			return nil, err
		}
		if err != nil {
			return nil, linuxLookupFailure("Open", p, "parent", err)
		}
		if err := d.Close(); err != nil {
			return nil, linuxFailure("Open", p, "release parent", err, gofs.EffectNone)
		}
	}
	if o.Security.Owner.Set || o.Security.Group.Set {
		if o.Exclusive {
			f, err := openLocalFD(open, root, linuxRelative(p), linuxLstatFlags, 0)
			if err == nil {
				return nil, linuxFailure("Open", p, "occupied", joinLocalClose(gofs.ErrExist, f), gofs.EffectNone)
			}
			if err == syscall.EAGAIN {
				return nil, err
			}
			if err != syscall.ENOENT {
				return nil, linuxLookupFailure("Open", p, "lookup", err)
			}
		}
		return nil, linuxFailure("Open", p, "creation policy", gofs.ErrNotSupported, gofs.EffectNone)
	}
	if err := ctx.Err(); err != nil {
		return nil, backend.ContextError(ctx, "Open", p, err)
	}
	f, err := openLocalFD(open, root, linuxRelative(p), flags.create, uint32(linuxCreateMode(o.Security)))
	if err == nil {
		return f, nil
	}
	// The kernel can insert the name before a later stream-open step fails.
	// A late ENOENT can describe stream acquisition, leaving publication uncertain.
	switch err {
	case syscall.EEXIST:
		if !o.Exclusive {
			return nil, err // Retry selection after losing the vacancy race.
		}
		return nil, &gofs.OpError{Op: "Open", Path: p, Stage: "insert", Code: gofs.ErrExist, Effect: gofs.EffectNone, Err: err}
	case syscall.ENAMETOOLONG:
		return nil, linuxLookupFailure("Open", p, "insert", err)
	case syscall.EACCES, syscall.EPERM, syscall.EROFS:
		return nil, &gofs.OpError{Op: "Open", Path: p, Stage: "insert", Code: gofs.ErrPermission, Effect: gofs.EffectUnknown, Err: err}
	default:
		return nil, linuxFailure("Open", p, "insert", err, gofs.EffectUnknown)
	}
}
