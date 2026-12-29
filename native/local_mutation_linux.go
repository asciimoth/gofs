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
	case syscall.EOPNOTSUPP, syscall.ENOSYS:
		code = gofs.ErrNotSupported
	default:
		return linuxFailure(op, p, stage, cause, gofs.EffectUnknown)
	}
	return &gofs.OpError{Op: op, Path: p, Stage: stage, Err: cause, Code: code, Effect: gofs.EffectNone}
}

// Bind the complete parent in one scoped lookup. The caller owns root and
// closes a distinct parent after the relative syscall. A concurrent move can
// take this parent outside the view, but cannot redirect the descriptor.
//
// @ requires root != nil
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> parent != nil && len(name) < syscall.PathMax
func changeParent(root *os.File, op string, p gofs.Path) (parent *os.File, name string, err error) {
	// @ goStringLength(p.value)
	base, _ := p.Base()
	if len(linuxRelative(p)) >= syscall.PathMax || len(base.String()) >= syscall.PathMax {
		return nil, "", linuxLookupFailure(op, p, "lookup", syscall.ENAMETOOLONG)
	}
	dir := p.Parent()
	if dir.IsRoot() {
		return root, base.String(), nil
	}
	parent, err = openLocalFD(linuxOpenat2, root, linuxRelative(dir), linuxSubFlags, 0)
	if err != nil {
		return nil, "", linuxLookupFailure(op, p, "parent", err)
	}
	return parent, base.String(), nil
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
	parent, name, err := changeParent(root, "Mkdir", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "Mkdir", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Mkdir", p, err)
	}
	if err := linuxMkdir(parent, name, directoryMode(s)); err != nil {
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
	parent, name, err := changeParent(root, "Remove", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "Remove", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Remove", p, err)
	}
	err = linuxUnlink(parent, name, false)
	if err == syscall.EISDIR {
		// Only EISDIR confirms that the first form did nothing.
		if err := ctx.Err(); err != nil {
			return backend.ContextError(ctx, "Remove", p, err)
		}
		err = linuxUnlink(parent, name, true)
		if err == syscall.EEXIST {
			return &gofs.OpError{Op: "Remove", Path: p, Stage: "rmdir", Code: gofs.ErrNotEmpty, Effect: gofs.EffectNone, Err: err}
		}
		if err == syscall.ENOTDIR {
			return &gofs.OpError{Op: "Remove", Path: p, Stage: "rmdir", Code: gofs.ErrConflict, Effect: gofs.EffectNone, Err: err}
		}
	}
	if err != nil {
		return changeFailure("Remove", p, "unlinkat", err)
	}
	return nil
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
		stage, cause := linuxRenameDetails(src, dst, err)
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
	samePath := src == dst
	success := gofs.EffectApplied
	if samePath {
		success = gofs.EffectNone
	}
	defer releaseChange(root, "Rename", src, success, &err)
	if src.IsRoot() || dst.IsRoot() {
		return gofs.ErrPermission
	}
	from, oldName, err := changeParent(root, "Rename", src)
	if err != nil {
		return err
	}
	if from != root {
		defer releaseChange(from, "Rename", src, success, &err)
	}
	// @ goStringLength(src.value)
	// @ goStringLength(dst.value)
	base, _ := dst.Base()
	to, newName := from, base.String()
	if src.Parent() != dst.Parent() {
		to, newName, err = changeParent(root, "Rename", dst)
		if err != nil {
			return err
		}
		if to != root {
			defer releaseChange(to, "Rename", dst, gofs.EffectApplied, &err)
		}
	} else if len(linuxRelative(dst)) >= syscall.PathMax || len(newName) >= syscall.PathMax {
		return linuxLookupFailure("Rename", dst, "lookup", syscall.ENAMETOOLONG)
	}
	if samePath || opts.Replace {
		// Linux can accept a same-inode rename before checking write access.
		if err := checkRenameAccess(from, src); err != nil {
			return err
		}
		if to != from {
			if err := checkRenameAccess(to, dst); err != nil {
				return err
			}
		}
	}
	if samePath {
		// The native same-slot no-op can also bypass mount-point protection.
		entry, err := checkedLocalFD(rawLinuxOpenSameMount(from, oldName))
		if err == syscall.EXDEV {
			return &gofs.OpError{Op: "Rename", Path: src, Stage: "mount point", Code: gofs.ErrPermission, Effect: gofs.EffectNone, Err: err}
		}
		if err != nil {
			return linuxLookupFailure("Rename", src, "source", err)
		}
		if err := entry.Close(); err != nil {
			return linuxFailure("Rename", src, "release source", err, gofs.EffectNone)
		}
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Rename", src, err)
	}
	// The native same-slot no-op confirms the source exists. Distinct paths
	// use the requested policy, including hard links to the same object.
	err = linuxRename(from, oldName, to, newName, opts.Replace || samePath)
	if err == nil {
		return nil
	}
	if err == syscall.EINVAL && !samePath && dst.HasPrefix(src) {
		return &gofs.OpError{Op: "Rename", Path: src, Stage: "renameat", Code: gofs.ErrInvalidPath, Effect: gofs.EffectNone, Err: err}
	}
	if opts.Replace && (err == syscall.ENOTEMPTY || err == syscall.EEXIST) {
		// Linux can reject an ancestor destination before checking the
		// source type. Refine that refusal with a literal lookup under the
		// selected parent. Never retry the rename.
		code := gofs.ErrNotEmpty
		if src.HasPrefix(dst) {
			info, lookupErr := statLocalOnThread(from, oldName, &localIDs{})
			if lookupErr == nil && !info.IsDir() {
				code = gofs.ErrIsDir
			}
		}
		return &gofs.OpError{Op: "Rename", Path: src, Stage: "replace", Code: code, Effect: gofs.EffectNone, Err: err}
	}
	return changeFailure("Rename", src, "renameat", err)
}

// @ requires parent != nil
func checkRenameAccess(parent *os.File, p gofs.Path) error {
	err := linuxCheckRenameParent(parent)
	if err == nil {
		return nil
	}
	if err == syscall.ENOSYS {
		return &gofs.OpError{Op: "Rename", Path: p, Stage: "parent access", Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: err}
	}
	return linuxFailure("Rename", p, "parent access", err, gofs.EffectNone)
}

// @ ensures ok == (0 < len(raw) && len(raw) < syscall.PathMax && noNUL(raw))
func linuxLinkText(raw string) (ok bool) {
	return 0 < len(raw) && len(raw) < syscall.PathMax && strings.IndexByte(raw, 0) < 0
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(o.Security)
// @ ensures err == nil ==> samePolicy(o.Security, CreateSecurity{})
// @ ensures err == nil ==> 0 < len(target.raw) && len(target.raw) < syscall.PathMax && noNUL(target.raw)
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
	if !linuxLinkText(target.String()) {
		return gofs.ErrInvalidLink
	}
	parent, name, err := changeParent(root, "CreateSymlink", p)
	if err != nil {
		return err
	}
	if parent != root {
		defer releaseChange(parent, "CreateSymlink", p, gofs.EffectApplied, &err)
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "CreateSymlink", p, err)
	}
	if err := linuxSymlink(parent, name, target.String()); err != nil {
		if err == syscall.ENAMETOOLONG {
			// A filesystem can impose a smaller limit on target text than
			// the syscall does. Check whether the same basename is valid
			// for a literal lookup before blaming the target.
			if _, lookupErr := localStat(parent, name); lookupErr == nil || lookupErr == syscall.ENOENT {
				return &gofs.OpError{Op: "CreateSymlink", Path: p, Stage: "target", Code: gofs.ErrInvalidLink, Effect: gofs.EffectNone, Err: err}
			}
		}
		return changeFailure("CreateSymlink", p, "symlinkat", err)
	}
	return nil
}
