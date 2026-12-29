package gofs

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"
)

type localFS struct {
	mu   sync.Mutex
	root *os.File
}

// @ requires fd != nil && os.Initialized(fd) && localSentinels()
// @ ensures view != nil && view.viewState()
func newLocalView(fd *os.File) (view FS) {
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
func openLocalPath(p Path) (view FS, err error) {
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
// @ ensures err == nil ==> f != nil && f.fileState(o.readable(), o.Write)
// @ ensures err != nil ==> f == nil
func (v *localFS) Open(ctx context.Context, p Path, o OpenOptions /*@ , ghost q perm @*/) (f File, err error) {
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
	f = &localFile{file: fd, path: p, read: o.readable(), write: o.Write}
	// @ fold f.fileState(o.readable(), o.Write)
	return f, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> child != nil && child.viewState()
// @ ensures err != nil ==> child == nil
func (v *localFS) Sub(ctx context.Context, p Path /*@ , ghost q perm @*/) (child FS, err error) {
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
func (v *localFS) OpenDir(ctx context.Context, p Path /*@ , ghost q perm @*/) (d Dir, err error) {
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
func (v *localFS) Lstat(ctx context.Context, p Path /*@ , ghost q perm @*/) (result Info, err error) {
	f, err := v.selectPathFD(ctx, "Lstat", p, linuxLstatFlags) // @ with: q
	if err != nil {
		return Info{}, err
	}
	info, err := statLocalAt(f, "")
	if err = joinLocalClose(err, f); err != nil {
		return Info{}, linuxFailure("Lstat", p, "stat", err, EffectNone)
	}
	return info, nil
}

// ref pins this call independently of concurrent Close. Call context methods
// outside the lifetime lock because a caller-supplied context may reenter FS.
//
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd) && ctx != nil && len(p.value) > 0 && localSentinels()
func (v *localFS) ref(ctx context.Context, op string, p Path /*@ , ghost q perm @*/) (fd *os.File, err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if nilContext(ctx) {
		return nil, ErrInvalidOptions
	}
	if len(p.value) == 0 {
		return nil, ErrInvalidPath
	}
	return v.retain(ctx, op, p /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q) && ctx != nil
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd) && localSentinels()
func (v *localFS) retain(ctx context.Context, op string, p Path /*@ , ghost q perm @*/) (fd *os.File, err error) {
	done := ctx.Done()
	// @ unfold acc(v.viewState(), q)
	v.mu.Lock( /*@ rootSlot{v}, q @*/ )
	// @ unfold rootSlot{v}()
	if v.root == nil {
		// @ fold rootSlot{v}()
		v.mu.Unlock( /*@ rootSlot{v} @*/ )
		// @ fold acc(v.viewState(), q)
		return nil, ErrClosed
	}
	if doneReady(done) {
		// @ fold rootSlot{v}()
		v.mu.Unlock( /*@ rootSlot{v} @*/ )
		// @ fold acc(v.viewState(), q)
		return nil, contextError(ctx, op, p, ctx.Err())
	}
	fd, err = checkedLocalFD(linuxDup(v.root))
	// @ fold rootSlot{v}()
	v.mu.Unlock( /*@ rootSlot{v} @*/ )
	// @ fold acc(v.viewState(), q)
	if err != nil {
		return nil, linuxFailure(op, p, "retain", err, EffectNone)
	}
	return fd, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> result != nil && os.Initialized(result) && localSentinels() && ctx != nil && len(p.value) > 0
func (v *localFS) selectPathFD(ctx context.Context, op string, p Path, flags uint64 /*@ , ghost q perm @*/) (result *os.File, err error) {
	// @ share result, err
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, err
	}
	if p.IsRoot() {
		return root, nil
	}
	defer finishLocal(root, &result, &err, op, p, EffectNone)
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
		return ErrClosed
	}
	if err := root.Close(); err != nil {
		return linuxFailure("Close", Root(), "close", err, EffectNone)
	}
	return nil
}

type localDir struct {
	ids      localIDs
	file     *os.File
	path     Path
	pending  []string
	terminal error // Report after the pending names have been consumed.
}

// @ requires d.dirState(closed)
// @ ensures d.dirState(true)
func (d *localDir) Close( /*@ ghost closed bool @*/ ) (err error) {
	// @ unfold d.dirState(closed)
	err = closeLocal(&d.file, d.path, false)
	d.path = Path{}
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
func finishLocal(temp *os.File, result **os.File, err *error, op string, p Path, effect Effect) {
	closeErr := temp.Close()
	if closeErr != nil {
		if *err == syscall.ENOENT || *err == syscall.EAGAIN {
			// A fallback lookup can return a raw retry signal. Releasing
			// its pin failed before any insertion or truncation.
			effect = EffectNone
		} else if *err != nil {
			_, effect = Classify(*err)
		}
		cause := errors.Join(*err, closeErr)
		if *result != nil {
			cause = errors.Join(cause, (*result).Close())
			*result = nil
		}
		*err = &OpError{Op: op, Path: p, Stage: "release", Effect: effect, Err: cause}
	}
	// @ assert closeErr == nil || *err != nil
}
