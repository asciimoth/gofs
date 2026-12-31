//go:build !ios

package native

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// @ requires canonicalPath(p.value) && len(p.value) <= maxPathLen
// @ ensures err == nil ==> view != nil && view.viewState()
// @ ensures err != nil ==> view == nil
func openLocalPath(p gofs.Path) (view gofs.FS, err error) {
	// @ establishLocalSentinels()
	base, err := darwinDirectory(nil, "/", false)
	if err != nil {
		return nil, darwinLookup("OpenLocal", p, "bootstrap", err)
	}
	if p.IsRoot() {
		return newLocalView(base), nil
	}
	root, err := darwinWalk(context.Background(), base, "OpenLocal", p, p, false, nil)
	if err != nil {
		return nil, err
	}
	return newLocalView(root), nil
}

// Reopen "." relative to the private duplicate. This checks access without
// using the caller's pathname or sharing a directory position.
//
// @ requires base != nil && os.Initialized(base)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd)
func bindLocalFile(base *os.File) (fd *os.File, err error) {
	return darwinWalk(context.Background(), base, "OpenLocalFromFile", gofs.Root(), gofs.Root(), false, nil)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> result != nil && os.Initialized(result) && ctx != nil && len(p.value) > 0 && localSentinels()
func (v *localFS) selectDirectory(ctx context.Context, op string, p gofs.Path, read bool /*@ , ghost q perm @*/) (result *os.File, err error) {
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, err
	}
	if p.IsRoot() && !read {
		return root, nil
	}
	return darwinWalk(ctx, root, op, p, p, read, nil)
}

// Consume start and return an independent directory descriptor. Each
// openat receives exactly one component, even for ..namedfork/rsrc.
// Only the selected directory can supply the next component. Renaming
// it can carry the rest of this walk outside the original tree.
//
// @ requires ctx != nil && start != nil && os.Initialized(start)
// @ ensures err == nil ==> result != nil && os.Initialized(result)
// @ ensures err != nil ==> result == nil
// @ preserves probe != nil ==> acc(probe)
func darwinWalk(ctx context.Context, start *os.File, op string, p, dir gofs.Path, read bool, probe *darwinAncestor) (result *os.File, err error) {
	rest := dir.String()
	if len(rest) > 1 {
		rest = rest[1:]
	} else {
		rest = "."
	}
	current := start
	// @ invariant current != nil && os.Initialized(current)
	// @ invariant probe != nil ==> acc(probe)
	for {
		name, tail, more := strings.Cut(rest, "/")
		next, openErr := darwinStep(current, name, read && !more, op, p)
		if closeErr := current.Close(); closeErr != nil {
			cause := errors.Join(openErr, closeErr)
			if next != nil {
				cause = joinLocalClose(cause, next)
			}
			return nil, localFailure(op, p, "release", cause, gofs.EffectNone)
		}
		if openErr != nil {
			return nil, openErr
		}
		if !more {
			return next, nil
		}
		// Release the previous directory before consulting caller code.
		// A canceled walk never submits the remaining components.
		if canceled := ctx.Err(); canceled != nil {
			failure := backend.ContextError(ctx, op, p, canceled)
			if closeErr := next.Close(); closeErr != nil {
				return nil, localFailure(op, p, "release", errors.Join(failure, closeErr), gofs.EffectNone)
			}
			return nil, failure
		}
		if probe != nil {
			if err := probe.observe(next); err != nil {
				return nil, localFailure(op, p, "ancestor", joinLocalClose(err, next), gofs.EffectNone)
			}
		}
		current, rest = next, tail
	}
}

// Some providers check O_DIRECTORY before reporting the no-follow
// violation. Refine ENOTDIR only when a literal stat confirms a link.
// Never retry the open with a weaker symlink policy.
//
// @ requires dir != nil
// @ ensures err == nil ==> fd != nil && os.Initialized(fd)
// @ ensures err != nil ==> fd == nil
func darwinStep(dir *os.File, name string, read bool, op string, p gofs.Path) (fd *os.File, err error) {
	if err := darwinName(name); err != nil {
		return nil, darwinLookup(op, p, "name", err)
	}
	fd, err = darwinDirectory(dir, name, read)
	if err == nil {
		return fd, nil
	}
	if err != syscall.ENOTDIR {
		return nil, darwinLookup(op, p, "walk", err)
	}
	info, lookupErr := statLocalOnThread(dir, name, &localIDs{})
	return nil, darwinDirectoryMismatch(op, p, info, lookupErr)
}

// A second lookup can see a replacement. If it fails or now sees a
// directory, retain the evidence without guessing the original kind.
//
// @ ensures failure != nil
func darwinDirectoryMismatch(op string, p gofs.Path, info gofs.Info, lookupErr error) (failure *gofs.OpError) {
	if lookupErr != nil {
		return localFailure(op, p, "walk", errors.Join(syscall.ENOTDIR, lookupErr), gofs.EffectNone)
	}
	failure = localFailure(op, p, "walk", syscall.ENOTDIR, gofs.EffectNone)
	if info.IsSymlink() {
		failure.Code = gofs.ErrSymlink
	} else if !info.IsDir() {
		failure.Code = gofs.ErrNotDir
	}
	return failure
}

// Borrow root. Return it directly for one-component paths. Otherwise
// the caller owns the returned parent and retains root for retries and
// for the other operand of a rename. Empty name denotes the root itself.
//
// @ requires ctx != nil && root != nil
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> parent != nil && len(name) < localPathMax
func changeParent(ctx context.Context, root *os.File, op string, p gofs.Path) (parent *os.File, name string, err error) {
	return darwinParent(ctx, root, op, p, nil)
}

// @ requires ctx != nil && root != nil
// @ preserves os.Initialized(root)
// @ preserves probe != nil ==> acc(probe)
// @ ensures err == nil ==> parent != nil && len(name) < localPathMax
func darwinParent(ctx context.Context, root *os.File, op string, p gofs.Path, probe *darwinAncestor) (parent *os.File, name string, err error) {
	if p.IsRoot() {
		return root, "", nil
	}
	// @ goStringLength(p.value)
	leaf, _ := p.Base()
	name = leaf.String()
	if err := darwinName(name); err != nil {
		return nil, "", darwinLookup(op, p, "name", err)
	}
	dir := p.Parent()
	if dir.IsRoot() {
		return root, name, nil
	}
	base, err := checkedLocalFD(localDup(root))
	if err != nil {
		return nil, "", localFailure(op, p, "retain", err, gofs.EffectNone)
	}
	parent, err = darwinWalk(ctx, base, op, p, dir, false, probe)
	return parent, name, err
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && len(name) < localPathMax && ctx != nil && len(p.value) > 0 && localSentinels()
func (v *localFS) selectLocalEntry(ctx context.Context, op string, p gofs.Path /*@ , ghost q perm @*/) (fd *os.File, name string, err error) {
	// @ share fd, err
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, "", err
	}
	fd, name, err = changeParent(ctx, root, op, p)
	if fd != root {
		finishLocal(root, &fd, &err, op, p, gofs.EffectNone)
	}
	return fd, name, err
}

// @ requires cause != nil
// @ ensures failure != nil
func darwinLookup(op string, p gofs.Path, stage string, cause error) (failure *gofs.OpError) {
	failure = localFailure(op, p, stage, cause, gofs.EffectNone)
	switch cause {
	case syscall.ENOENT:
		failure.Code = gofs.ErrNotExist
	case syscall.ENOTDIR:
		failure.Code = gofs.ErrNotDir
	case syscall.EISDIR:
		failure.Code = gofs.ErrIsDir
	case syscall.ELOOP:
		failure.Code = gofs.ErrSymlink
	case syscall.ENAMETOOLONG:
		failure.Code = gofs.ErrNameTooLong
	case syscall.EILSEQ:
		failure.Code = gofs.ErrInvalidName
	case syscall.ENOSYS, syscall.ENOTSUP, syscall.EOPNOTSUPP:
		failure.Code = gofs.ErrNotSupported
	}
	return failure
}
