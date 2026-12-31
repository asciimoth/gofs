package native

import (
	"context"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// Bind the complete parent in one scoped lookup. The caller owns root and
// closes a distinct parent after the relative syscall. A concurrent move can
// take this parent outside the view, but cannot redirect the descriptor.
//
// @ requires root != nil
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> parent != nil && len(name) < syscall.PathMax
func changeParent(_ context.Context, root *os.File, op string, p gofs.Path) (parent *os.File, name string, err error) {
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

func localModeSupport(parent *os.File, s gofs.CreateSecurity) error { return nil }

func localOwnershipSupport(fd *os.File) error { return nil }

// @ requires ctx != nil && parent != nil && len(name) < syscall.PathMax
func removeLocalAt(ctx context.Context, p gofs.Path, parent *os.File, name string) error {
	err := localUnlink(parent, name, false)
	if err == syscall.EISDIR {
		// Only EISDIR confirms that the first form did nothing.
		if err := ctx.Err(); err != nil {
			return backend.ContextError(ctx, "Remove", p, err)
		}
		err = localUnlink(parent, name, true)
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

type renameSlot struct {
	parent *os.File
	name   string
}

// @ requires ctx != nil && root != nil
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> slot.parent != nil && len(slot.name) < localPathMax
func renameParent(ctx context.Context, root *os.File, p, other gofs.Path) (slot renameSlot, err error) {
	parent, name, err := changeParent(ctx, root, "Rename", p)
	return renameSlot{parent: parent, name: name}, err
}

// @ requires ctx != nil && oldSlot.parent != nil && newSlot.parent != nil && len(oldSlot.name) < localPathMax && len(newSlot.name) < localPathMax
// @ requires localSentinels() && len(src.value) <= maxPathLen && len(dst.value) <= maxPathLen
// @ preserves acc(success)
// @ ensures err == nil && src == dst ==> *success == old(*success)
func renameLocalAt(ctx context.Context, src, dst gofs.Path, opts gofs.RenameOptions, oldSlot, newSlot renameSlot, success *gofs.Effect) (err error) {
	from, oldName := oldSlot.parent, oldSlot.name
	to, newName := newSlot.parent, newSlot.name
	if len(linuxRelative(dst)) >= syscall.PathMax {
		return linuxLookupFailure("Rename", dst, "lookup", syscall.ENAMETOOLONG)
	}
	samePath := src == dst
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
			return localFailure("Rename", src, "release source", err, gofs.EffectNone)
		}
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Rename", src, err)
	}
	// The native same-slot no-op confirms the source exists. Distinct paths
	// use the requested policy, including hard links to the same object.
	err = linuxRename(from, oldName, to, newName, opts.Replace || samePath)
	if err == nil {
		if !samePath {
			*success = gofs.EffectApplied
		}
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
	return localFailure("Rename", p, "parent access", err, gofs.EffectNone)
}
