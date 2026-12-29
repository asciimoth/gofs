package native

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"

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
		err = linuxFailure("Read", f.path, "read", err, gofs.EffectNone)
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
		effect := linuxMutationEffect(err, n)
		err = linuxFailure("Write", f.path, "write", err, effect)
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
		return linuxFailure("Close", path, "close", err, effect)
	}
	return nil
}

const localOpenAttempts = 8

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

// Read the effect when the defer runs, after stream selection or truncation.
//
// @ requires root != nil && acc(result) && acc(err) && acc(effect, 1/2)
// @ ensures acc(result) && acc(err) && acc(effect, 1/2)
// @ ensures *err == nil ==> old(*err) == nil && *result == old(*result)
func finishLocalStream(root *os.File, result **os.File, err *error, p gofs.Path, effect *gofs.Effect) {
	finishLocal(root, result, err, "Open", p, *effect)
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

// @ requires ctx != nil && f != nil
// @ ensures err == nil ==> fd != nil
func admitLocal(ctx context.Context, f *os.File, p gofs.Path, o gofs.OpenOptions) (fd *os.File, err error) {
	if o.Truncate {
		if err := ctx.Err(); err != nil {
			err = backend.ContextError(ctx, "Open", p, err)
			if closeErr := f.Close(); closeErr != nil {
				err = linuxFailure("Open", p, "release", errors.Join(err, closeErr), gofs.EffectNone)
			}
			return nil, err
		}
		if err := f.Truncate(0); err != nil {
			return nil, linuxFailure("Open", p, "truncate", joinLocalClose(err, f), linuxMutationEffect(err, 0))
		}
	}
	return f, nil
}
