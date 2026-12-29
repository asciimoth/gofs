package native

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

type localFS struct {
	mu   sync.Mutex
	root *os.File
}

// @ requires fd != nil && os.Initialized(fd) && localSentinels()
// @ ensures view != nil && view.viewState()
func newLocalView(fd *os.File) (view gofs.FS) {
	v := &localFS{root: fd}
	// @ fold rootSlot{v}()
	// @ v.mu.SetInv(rootSlot{v})
	view = v
	// @ fold view.viewState()
	return view
}

// @ requires canonicalPath(p.value) && len(p.value) <= maxPathLen
// @ ensures err == nil ==> view != nil && view.viewState()
// @ ensures err != nil ==> view == nil
func openLocalPath(p gofs.Path) (view gofs.FS, err error) {
	fd, err := bindLocal(p, linuxOpenat2)
	if err != nil {
		return nil, err
	}
	// @ establishLocalSentinels()
	return newLocalView(fd), nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> validFlags(o) && validSecurity(o.Security)
// @ ensures err == nil ==> f != nil && f.fileState(o.Readable(), o.Write)
// @ ensures err != nil ==> f == nil
func (v *localFS) Open(ctx context.Context, p gofs.Path, o gofs.OpenOptions /*@ , ghost q perm @*/) (f gofs.File, err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if err := o.Validate(); err != nil {
		return nil, err
	}
	root, err := v.ref(ctx, "Open", p) // @ with: q
	if err != nil {
		return nil, err
	}
	fd, err := openLocalStream(ctx, root, p, o, linuxOpenat2, linuxReopen)
	if err != nil {
		return nil, err
	}
	f = &localFile{file: fd, path: p, read: o.Readable(), write: o.Write}
	// @ fold f.fileState(o.Readable(), o.Write)
	return f, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> child != nil && child.viewState()
// @ ensures err != nil ==> child == nil
func (v *localFS) Sub(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (child gofs.FS, err error) {
	f, err := v.selectPathFD(ctx, "Sub", p, linuxSubFlags) // @ with: q
	if err != nil {
		return nil, err
	}
	return newLocalView(f), nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> d != nil && d.dirState(false)
// @ ensures err != nil ==> d == nil
func (v *localFS) OpenDir(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (d gofs.Dir, err error) {
	root, err := v.ref(ctx, "OpenDir", p) // @ with: q
	if err != nil {
		return nil, err
	}
	f, err := openLocalDirectory(root, p, linuxOpenat2)
	if err != nil {
		return nil, err
	}
	d = &localDir{file: f, path: p}
	// @ fold d.dirState(false)
	return d, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> result == Info{}
// @ ensures err == nil ==> KindFile <= result.Kind && result.Kind <= KindOther
// @ ensures result.SizeKnown ==> result.Kind == KindFile && result.Size >= 0
func (v *localFS) Lstat(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (result gofs.Info, err error) {
	f, err := v.selectPathFD(ctx, "Lstat", p, linuxLstatFlags) // @ with: q
	if err != nil {
		return gofs.Info{}, err
	}
	info, err := statLocalAt(f, "")
	if err = joinLocalClose(err, f); err != nil {
		return gofs.Info{}, linuxFailure("Lstat", p, "stat", err, gofs.EffectNone)
	}
	return info, nil
}

// ref pins this call independently of concurrent Close. Call context methods
// outside the lifetime lock because a caller-supplied context may reenter FS.
//
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd) && ctx != nil && len(p.value) > 0 && localSentinels()
func (v *localFS) ref(ctx context.Context, op string, p gofs.Path /*@ , ghost q perm @*/) (fd *os.File, err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if fssupport.NilContext(ctx) {
		return nil, gofs.ErrInvalidOptions
	}
	if len(p.String()) == 0 {
		return nil, gofs.ErrInvalidPath
	}
	return v.retain(ctx, op, p /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q) && ctx != nil
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd) && localSentinels()
func (v *localFS) retain(ctx context.Context, op string, p gofs.Path /*@ , ghost q perm @*/) (fd *os.File, err error) {
	done := ctx.Done()
	// @ unfold acc(v.viewState(), q)
	v.mu.Lock( /*@ rootSlot{v}, q @*/ )
	// @ unfold rootSlot{v}()
	if v.root == nil {
		// @ fold rootSlot{v}()
		v.mu.Unlock( /*@ rootSlot{v} @*/ )
		// @ fold acc(v.viewState(), q)
		return nil, gofs.ErrClosed
	}
	if fssupport.DoneReady(done) {
		// @ fold rootSlot{v}()
		v.mu.Unlock( /*@ rootSlot{v} @*/ )
		// @ fold acc(v.viewState(), q)
		return nil, backend.ContextError(ctx, op, p, ctx.Err())
	}
	fd, err = checkedLocalFD(linuxDup(v.root))
	// @ fold rootSlot{v}()
	v.mu.Unlock( /*@ rootSlot{v} @*/ )
	// @ fold acc(v.viewState(), q)
	if err != nil {
		return nil, linuxFailure(op, p, "retain", err, gofs.EffectNone)
	}
	return fd, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> result != nil && os.Initialized(result) && localSentinels() && ctx != nil && len(p.value) > 0
func (v *localFS) selectPathFD(ctx context.Context, op string, p gofs.Path, flags uint64 /*@ , ghost q perm @*/) (result *os.File, err error) {
	// @ share result, err
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, err
	}
	if p.IsRoot() {
		return root, nil
	}
	defer finishLocal(root, &result, &err, op, p, gofs.EffectNone)
	result, err = openLocalFD(linuxOpenat2, root, linuxRelative(p), flags, 0)
	if err != nil {
		return nil, linuxLookupFailure(op, p, "lookup", err)
	}
	return result, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
func (v *localFS) Close( /*@ ghost q perm @*/ ) error {
	// @ unfold acc(v.viewState(), q)
	v.mu.Lock( /*@ rootSlot{v}, q @*/ )
	// @ unfold rootSlot{v}()
	root := v.root
	v.root = nil
	// @ fold rootSlot{v}()
	v.mu.Unlock( /*@ rootSlot{v} @*/ )
	// @ fold acc(v.viewState(), q)
	if root == nil {
		return gofs.ErrClosed
	}
	if err := root.Close(); err != nil {
		return linuxFailure("Close", gofs.Root(), "close", err, gofs.EffectNone)
	}
	return nil
}

type localDir struct {
	ids      localIDs
	file     *os.File
	path     gofs.Path
	pending  []string
	terminal error // Report after the pending names have been consumed.
}

// @ requires d.dirState(closed)
// @ ensures d.dirState(true)
func (d *localDir) Close( /*@ ghost closed bool @*/ ) (err error) {
	// @ unfold d.dirState(closed)
	err = closeLocal(&d.file, d.path, false)
	d.path = gofs.Path{}
	d.pending = nil
	d.terminal = nil
	d.ids = localIDs{}
	// @ fold d.dirState(true)
	return err
}

// finishLocal releases an intermediate descriptor. A cleanup failure also
// retires any pending result handle, preserving the whole call's effect.
//
// @ requires temp != nil && acc(result) && acc(err)
// @ ensures acc(result) && acc(err)
// @ ensures *err == nil ==> old(*err) == nil && *result == old(*result)
// @ ensures *err != nil && (old(*err) == nil || old(*result) == nil) ==> *result == nil
func finishLocal(temp *os.File, result **os.File, err *error, op string, p gofs.Path, effect gofs.Effect) {
	closeErr := temp.Close()
	if closeErr != nil {
		if *err == syscall.ENOENT || *err == syscall.EAGAIN {
			// A fallback lookup can return a raw retry signal. Releasing
			// its pin failed before any insertion or truncation.
			effect = gofs.EffectNone
		} else if *err != nil {
			_, effect = gofs.Classify(*err)
		}
		cause := errors.Join(*err, closeErr)
		if *result != nil {
			cause = errors.Join(cause, (*result).Close())
			*result = nil
		}
		*err = &gofs.OpError{Op: op, Path: p, Stage: "release", Effect: effect, Err: cause}
	}
	// @ assert closeErr == nil || *err != nil
}
