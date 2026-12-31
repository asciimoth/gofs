//go:build linux || (darwin && !ios)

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
	fd, err := acquireLocalStream(ctx, root, p, o)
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
	f, err := v.selectDirectory(ctx, "Sub", p, false) // @ with: q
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
	f, err := v.selectDirectory(ctx, "OpenDir", p, true) // @ with: q
	if err != nil {
		return nil, err
	}
	d = &localDir{file: f, path: p}
	// @ fold d.dirState(false)
	return d, nil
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
	fd, err = checkedLocalFD(localDup(v.root))
	// @ fold rootSlot{v}()
	v.mu.Unlock( /*@ rootSlot{v} @*/ )
	// @ fold acc(v.viewState(), q)
	if err != nil {
		return nil, localFailure(op, p, "retain", err, gofs.EffectNone)
	}
	return fd, nil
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
		return localFailure("Close", gofs.Root(), "close", err, gofs.EffectNone)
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
// @ ensures *err == syscall.EEXIST ==> old(*err) == syscall.EEXIST
func finishLocal(temp *os.File, result **os.File, err *error, op string, p gofs.Path, effect gofs.Effect) {
	closeErr := temp.Close()
	if closeErr != nil {
		if *err == syscall.ENOENT || *err == syscall.EAGAIN || *err == syscall.EEXIST {
			// A raw retry signal confirms that neither insertion nor
			// truncation occurred. The cleanup failure stops the retry.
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
