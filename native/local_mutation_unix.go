//go:build linux || (darwin && !ios)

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

// A release failure cannot undo a committed mutation or make an uncertain
// outcome safe to retry. Report the cleanup error alongside any earlier cause.
//
// @ requires fd != nil && acc(err)
// @ ensures acc(err)
// @ ensures *err == nil ==> old(*err) == nil
func releaseChange(fd *os.File, op string, p gofs.Path, success gofs.Effect, err *error) {
	if closeErr := fd.Close(); closeErr != nil {
		effect := success
		if *err != nil {
			_, effect = gofs.Classify(*err)
		}
		*err = &gofs.OpError{Op: op, Path: p, Stage: "release", Err: errors.Join(*err, closeErr), Effect: effect}
	}
}

// Preserve ambiguous native errors. EXDEV here comes from a rename between
// selected parents. During scoped selection the same errno means ErrEscape.
//
// @ requires cause != nil
// @ ensures failure != nil
func changeFailure(op string, p gofs.Path, stage string, cause error) (failure error) {
	var code error
	switch cause {
	case syscall.EPERM, syscall.EACCES, syscall.EROFS:
		code = gofs.ErrPermission
	case syscall.ENOENT:
		code = gofs.ErrNotExist
	case syscall.ENAMETOOLONG:
		code = gofs.ErrNameTooLong
	case syscall.EEXIST:
		code = gofs.ErrExist
	case syscall.ENOTEMPTY:
		code = gofs.ErrNotEmpty
	case syscall.ENOTDIR:
		code = gofs.ErrNotDir
	case syscall.EISDIR:
		code = gofs.ErrIsDir
	case syscall.EXDEV:
		code = gofs.ErrCrossDevice
	default:
		if !localUnsupported(cause) {
			return localFailure(op, p, stage, cause, gofs.EffectUnknown)
		}
		code = gofs.ErrNotSupported
	}
	return &gofs.OpError{Op: op, Path: p, Stage: stage, Err: cause, Code: code, Effect: gofs.EffectNone}
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(s)
// @ ensures err == nil ==> !s.Owner.Set && !s.Group.Set
func (v *localFS) Mkdir(ctx context.Context, p gofs.Path, s gofs.CreateSecurity /*@ , ghost q perm @*/) (err error) {
	// @ share err
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if err := s.Validate(); err != nil {
		return err
	}
	root, err := v.ref(ctx, "Mkdir", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(root, "Mkdir", p, gofs.EffectApplied, &err)
	if p.IsRoot() {
		return gofs.ErrExist
	}
	if s.Owner.Set || s.Group.Set {
		return gofs.ErrNotSupported
	}
	parent, name, err := changeParent(ctx, root, "Mkdir", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "Mkdir", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Mkdir", p, err)
	}
	if err := localModeSupport(parent, s); err != nil {
		return localCapabilityFailure("Mkdir", p, "creation policy", err)
	}
	if err := localMkdir(parent, name, directoryMode(s)); err != nil {
		return changeFailure("Mkdir", p, "mkdirat", err)
	}
	return nil
}

// @ ensures s.Perm.Set ==> mode == s.Perm.Value
// @ ensures !s.Perm.Set ==> mode == (s.Access == OwnerOnly ? 0700 : 0777)
func directoryMode(s gofs.CreateSecurity) (mode gofs.Mode) {
	if s.Perm.Set {
		return s.Perm.Value
	}
	if s.Access == gofs.OwnerOnly {
		return 0700
	}
	return 0777
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/"
func (v *localFS) Remove(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (err error) {
	// @ share err
	root, err := v.ref(ctx, "Remove", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(root, "Remove", p, gofs.EffectApplied, &err)
	if p.IsRoot() {
		return gofs.ErrPermission
	}
	parent, name, err := changeParent(ctx, root, "Remove", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "Remove", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Remove", p, err)
	}
	return removeLocalAt(ctx, p, parent, name)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(src.value) > 0 && src.value != "/" && dst.value != "/" && len(dst.value) > 0
func (v *localFS) Rename(ctx context.Context, src, dst gofs.Path, opts gofs.RenameOptions /*@ , ghost q perm @*/) (err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	// @ goStringLength(dst.value)
	if !dst.IsValid() {
		return gofs.ErrInvalidPath
	}
	if err := v.rename(ctx, src, dst, opts /*@ , q @*/); err != nil {
		code, effect := gofs.Classify(err)
		stage, cause := localRenameDetails(src, dst, err)
		return &gofs.OpError{Op: "Rename", Path: src, NewPath: dst, Stage: stage, Code: code, Effect: effect, Err: cause}
	}
	return nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(src.value) > 0 && src.value != "/" && dst.value != "/"
func (v *localFS) rename(ctx context.Context, src, dst gofs.Path, opts gofs.RenameOptions /*@ , ghost q perm @*/) (err error) {
	// @ share err
	root, err := v.ref(ctx, "Rename", src /*@ , q @*/)
	if err != nil {
		return err
	}
	// Distinct paths may turn out to be aliases. Only the backend knows
	// whether a successful rename actually submitted a change.
	success := gofs.EffectNone // @ addressable: success
	defer releaseRename(root, src, &success, &err)
	if src.IsRoot() || dst.IsRoot() {
		return gofs.ErrPermission
	}
	from, err := renameParent(ctx, root, src, dst)
	if err != nil {
		return err
	}
	if from.parent != root {
		defer releaseRename(from.parent, src, &success, &err)
	}
	// @ goStringLength(src.value)
	// @ goStringLength(dst.value)
	base, _ := dst.Base()
	to := renameSlot{parent: from.parent, name: base.String()}
	if src.Parent() != dst.Parent() {
		to, err = renameParent(ctx, root, dst, src)
		if err != nil {
			return err
		}
		if to.parent != root {
			defer releaseRename(to.parent, dst, &success, &err)
		}
	} else if len(to.name) >= localPathMax {
		return &gofs.OpError{Op: "Rename", Path: dst, Stage: "lookup", Code: gofs.ErrNameTooLong, Effect: gofs.EffectNone, Err: syscall.ENAMETOOLONG}
	}
	return renameLocalAt(ctx, src, dst, opts, from, to, &success)
}

// @ requires fd != nil && acc(success, 1/2) && acc(err)
// @ ensures acc(success, 1/2) && acc(err)
// @ ensures *err == nil ==> old(*err) == nil
func releaseRename(fd *os.File, p gofs.Path, success *gofs.Effect, err *error) {
	releaseChange(fd, "Rename", p, *success, err)
}

// @ ensures ok == (0 < len(raw) && len(raw) < localPathMax && noNUL(raw))
func localLinkText(raw string) (ok bool) {
	return 0 < len(raw) && len(raw) < localPathMax && strings.IndexByte(raw, 0) < 0
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(o.Security)
// @ ensures err == nil ==> samePolicy(o.Security, CreateSecurity{})
// @ ensures err == nil ==> 0 < len(target.raw) && len(target.raw) < localPathMax && noNUL(target.raw)
func (v *localFS) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, o gofs.SymlinkOptions /*@ , ghost q perm @*/) (err error) {
	// @ share err
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if err := o.Security.Validate(); err != nil {
		return err
	}
	root, err := v.ref(ctx, "CreateSymlink", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(root, "CreateSymlink", p, gofs.EffectApplied, &err)
	if p.IsRoot() {
		return gofs.ErrExist
	}
	if !o.Security.Equal(gofs.CreateSecurity{}) {
		return gofs.ErrNotSupported
	}
	if !localLinkText(target.String()) {
		return gofs.ErrInvalidLink
	}
	parent, name, err := changeParent(ctx, root, "CreateSymlink", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "CreateSymlink", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "CreateSymlink", p, err)
	}
	if err := localSymlink(parent, name, target.String()); err != nil {
		if err == syscall.ENAMETOOLONG {
			// A filesystem can impose a smaller limit on target text than
			// the syscall does. Check whether the same basename is valid
			// for a literal lookup before blaming the target.
			if _, lookupErr := statLocalOnThread(parent, name, &localIDs{}); lookupErr == nil || lookupErr == syscall.ENOENT {
				return &gofs.OpError{Op: "CreateSymlink", Path: p, Stage: "target", Code: gofs.ErrInvalidLink, Effect: gofs.EffectNone, Err: err}
			}
		}
		return changeFailure("CreateSymlink", p, "symlinkat", err)
	}
	return nil
}

// localCreateMode is the mode supplied at insertion, before ACL or umask filtering.
//
// @ requires validSecurity(s)
// @ ensures 0 <= mode && mode <= 0xffffffff
// @ ensures s.Perm.Set ==> mode == s.Perm.Value
// @ ensures !s.Perm.Set ==> mode == (s.Access == OwnerOnly ? 0600 : 0666)
func localCreateMode(s gofs.CreateSecurity) (mode gofs.Mode) {
	if s.Perm.Set {
		// @ goFileModeBounds(s.Perm.Value)
		return s.Perm.Value
	}
	if s.Access == gofs.OwnerOnly {
		return 0600
	}
	return 0666
}
