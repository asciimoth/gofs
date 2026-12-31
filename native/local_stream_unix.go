//go:build linux || (darwin && !ios)

package native

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

type localFile struct {
	file        *os.File
	path        gofs.Path
	read, write bool
}

// @ requires f.fileState(read, write) && buffer(p)
// @ ensures f.fileState(read, write) && buffer(p)
// @ ensures 0 <= n && n <= len(p)
// @ ensures !read ==> n == 0 && err != nil
// @ ensures !read ==> (unfolding buffer(p) in forall i int :: 0 <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i]))
func (f *localFile) Read(p []byte /*@ , ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)
	if f.file == nil {
		// @ fold f.fileState(read, write)
		return 0, gofs.ErrClosed
	}
	if !f.read {
		// @ fold f.fileState(read, write)
		return 0, gofs.ErrPermission
	}
	// @ unfold buffer(p)
	n, err = f.file.Read(p)
	// @ fold buffer(p)
	if n < 0 || n > len(p) {
		failure := &gofs.OpError{Op: "Read", Path: f.path, Stage: "invalid read count", Effect: gofs.EffectNone, Err: err}
		// @ fold f.fileState(read, write)
		return 0, failure
	}
	if err != nil && err != io.EOF {
		err = localFailure("Read", f.path, "read", err, gofs.EffectNone)
		// @ fold f.fileState(read, write)
		return n, err
	}
	// @ fold f.fileState(read, write)
	return n, err
}

// @ requires f.fileState(read, write) && 0 < q && q <= 1
// @ requires forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures f.fileState(read, write)
// @ ensures forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
// @ ensures 0 <= n && n <= len(p) && (n < len(p) ==> err != nil)
// @ ensures !write ==> n == 0 && err != nil
func (f *localFile) Write(p []byte /*@ , ghost q perm, ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)
	if f.file == nil {
		// @ fold f.fileState(read, write)
		return 0, gofs.ErrClosed
	}
	if !f.write {
		// @ fold f.fileState(read, write)
		return 0, gofs.ErrPermission
	}
	n, err = f.file.Write(p) // @ with: q/2
	if n < 0 || n > len(p) {
		failure := &gofs.OpError{Op: "Write", Path: f.path, Stage: "invalid write count", Effect: gofs.EffectUnknown, Err: err}
		// @ fold f.fileState(read, write)
		return 0, failure
	}
	if n < len(p) && err == nil {
		failure := &gofs.OpError{Op: "Write", Path: f.path, Stage: "short write", Effect: gofs.EffectUnknown, Err: io.ErrShortWrite}
		// @ fold f.fileState(read, write)
		return n, failure
	}
	if err != nil {
		effect := localMutationEffect(err, n)
		err = localFailure("Write", f.path, "write", err, effect)
		// @ fold f.fileState(read, write)
		return n, err
	}
	// @ fold f.fileState(read, write)
	return n, nil
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(false, false)
func (f *localFile) Close( /*@ ghost read bool, ghost write bool @*/ ) (err error) {
	// @ unfold f.fileState(read, write)
	err = closeLocal(&f.file, f.path, f.write)
	f.path = gofs.Path{}
	// @ fold f.fileState(false, false)
	return err
}

// @ requires acc(slot) && ErrClosed != nil
// @ ensures acc(slot) && *slot == nil
// @ ensures old(*slot) == nil ==> err != nil
func closeLocal(slot **os.File, path gofs.Path, writable bool) (err error) {
	f := *slot
	if f == nil {
		return gofs.ErrClosed
	}
	*slot = nil
	if err := f.Close(); err != nil {
		// A writable file can report delayed writeback errors on close.
		effect := gofs.EffectNone
		if writable {
			effect = gofs.EffectUnknown
		}
		return localFailure("Close", path, "close", err, effect)
	}
	return nil
}

const localOpenAttempts = 8

// Read the effect when the defer runs, after stream selection or truncation.
//
// @ requires root != nil && acc(result) && acc(err) && acc(effect, 1/2)
// @ ensures acc(result) && acc(err) && acc(effect, 1/2)
// @ ensures *err == nil ==> old(*err) == nil && *result == old(*result)
// @ ensures *err != nil && (old(*err) == nil || old(*result) == nil) ==> *result == nil
func finishLocalStream(root *os.File, result **os.File, err *error, p gofs.Path, effect *gofs.Effect) {
	finishLocal(root, result, err, "Open", p, *effect)
}

// @ requires ctx != nil && f != nil
// @ ensures (err == nil) == (fd != nil)
// @ ensures err == nil ==> fd == f
func admitLocal(ctx context.Context, f *os.File, p gofs.Path, o gofs.OpenOptions) (fd *os.File, err error) {
	if o.Truncate {
		if err := ctx.Err(); err != nil {
			err = backend.ContextError(ctx, "Open", p, err)
			if closeErr := f.Close(); closeErr != nil {
				err = localFailure("Open", p, "release", errors.Join(err, closeErr), gofs.EffectNone)
			}
			return nil, err
		}
		if err := f.Truncate(0); err != nil {
			return nil, truncateFailure("Open", p, err, f.Close())
		}
	}
	return f, nil
}
