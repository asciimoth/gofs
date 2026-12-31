//go:build !ios

package native

import (
	"context"
	"os"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// Darwin can report EPERM both for a real denial and for unlink of
// a directory. Choose the operation by a literal observation and retry
// only definitive type mismatches.
//
// @ requires ctx != nil && parent != nil && len(name) < localPathMax
func removeLocalAt(ctx context.Context, p gofs.Path, parent *os.File, name string) error {
	// @ invariant 0 <= i && i <= localOpenAttempts
	for i := 0; i < localOpenAttempts; i++ {
		info, err := statLocalOnThread(parent, name, &localIDs{})
		if err != nil {
			return darwinLookup("Remove", p, "lookup", err)
		}
		if err := ctx.Err(); err != nil {
			return backend.ContextError(ctx, "Remove", p, err)
		}
		err = localUnlink(parent, name, info.IsDir())
		if err == nil {
			return nil
		}
		if info.IsDir() && err == syscall.EBUSY {
			// Some filesystems refuse removal while a directory is open.
			return localFailure("Remove", p, "rmdir", err, gofs.EffectNone)
		}
		if info.IsDir() && err == syscall.EEXIST {
			return &gofs.OpError{Op: "Remove", Path: p, Stage: "rmdir", Code: gofs.ErrNotEmpty, Err: err, Effect: gofs.EffectNone}
		}
		mismatch := (info.IsDir() && err == syscall.ENOTDIR) || (!info.IsDir() && err == syscall.EISDIR)
		if !mismatch {
			return changeFailure("Remove", p, "unlinkat", err)
		}
	}
	return gofs.ErrConflict
}

// In a stable tree only the directory at the other operand's depth can
// be its alias. Sample it during the longer walk, before releasing the
// descriptor. The immediate parent is already checked at submission.
type darwinAncestor struct {
	depth int
	dev   int32
	ino   uint64
	known bool
}

// @ requires dir != nil
// @ preserves acc(a)
// @ ensures a.depth == (old(a.depth) > 0 ? old(a.depth)-1 : old(a.depth))
// @ ensures old(a.depth) != 1 ==> err == nil && a.known == old(a.known) && a.ino == old(a.ino) && a.dev == old(a.dev)
// @ ensures old(a.depth) == 1 && err == nil ==> a.known
func (a *darwinAncestor) observe(dir *os.File) (err error) {
	if a.depth <= 0 {
		return nil
	}
	a.depth--
	if a.depth != 0 {
		return nil
	}
	st, err := darwinStat(dir, "")
	if err != nil {
		return err
	}
	a.dev, a.ino, a.known = st.Dev, st.Ino, true
	return nil
}

// @ ensures same == (a.known && a.dev == st.Dev && a.ino == st.Ino)
func (a darwinAncestor) matches(st unix.Stat_t) (same bool) {
	return a.known && a.dev == st.Dev && a.ino == st.Ino
}

type renameSlot struct {
	parent   *os.File
	name     string
	ancestor darwinAncestor
}

// @ requires ctx != nil && root != nil
// @ preserves os.Initialized(root)
// @ ensures err == nil ==> slot.parent != nil && len(slot.name) < localPathMax
func renameParent(ctx context.Context, root *os.File, p, other gofs.Path) (slot renameSlot, err error) {
	probe := darwinAncestor{depth: strings.Count(other.String(), "/")} // @ addressable: probe
	parent, name, err := darwinParent(ctx, root, "Rename", p, &probe)
	return renameSlot{parent: parent, name: name, ancestor: probe}, err
}

// @ requires ctx != nil && oldSlot.parent != nil && newSlot.parent != nil && len(oldSlot.name) < localPathMax && len(newSlot.name) < localPathMax
// @ requires localSentinels() && len(src.value) <= maxPathLen && len(dst.value) <= maxPathLen
// @ preserves acc(success)
// @ ensures err == nil && src == dst ==> *success == old(*success)
func renameLocalAt(ctx context.Context, src, dst gofs.Path, opts gofs.RenameOptions, oldSlot, newSlot renameSlot, success *gofs.Effect) (err error) {
	from, oldName := oldSlot.parent, oldSlot.name
	to, newName := newSlot.parent, newSlot.name
	if err := darwinName(newName); err != nil {
		return darwinLookup("Rename", dst, "name", err)
	}
	source, err := darwinStat(from, oldName)
	if err != nil {
		return darwinLookup("Rename", src, "source", err)
	}
	parent, err := darwinStat(from, "")
	if err != nil {
		return localFailure("Rename", src, "source parent", err, gofs.EffectNone)
	}
	// An exact-path no-op must not bypass mount-point protection.
	if source.Dev != parent.Dev {
		return gofs.ErrPermission
	}
	if src == dst {
		return darwinNoop(from, oldName, src)
	}
	other := parent
	if from != to {
		other, err = darwinStat(to, "")
		if err != nil {
			return localFailure("Rename", dst, "destination parent", err, gofs.EffectNone)
		}
		if parent.Dev != other.Dev {
			return gofs.ErrCrossDevice
		}
	}
	if !opts.Replace {
		if err := darwinCheckExclusive(from); err != nil {
			return localCapabilityFailure("Rename", src, "volume", err)
		}
		if from != to {
			if err := darwinCheckExclusive(to); err != nil {
				return localCapabilityFailure("Rename", dst, "volume", err)
			}
		}
	}
	dest, err := darwinStat(to, newName)
	if err != nil && err != syscall.ENOENT {
		return darwinLookup("Rename", dst, "destination", err)
	}
	// An occupied slot wins over a move below self only for no-replace.
	if err == nil && !opts.Replace {
		return gofs.ErrExist
	}
	// Both parents and the source are on the same device. The selected
	// parent can be the source itself even if their spellings differ.
	if source.Ino == other.Ino || newSlot.ancestor.matches(source) || dst.HasPrefix(src) {
		return gofs.ErrInvalidPath
	}
	if err == nil {
		if dest.Dev != other.Dev {
			return gofs.ErrPermission
		}
		if dest.Ino == parent.Ino || oldSlot.ancestor.matches(dest) || src.HasPrefix(dst) {
			kind, _ := localMode(uint32(source.Mode))
			if kind == gofs.KindDirectory {
				return gofs.ErrNotEmpty
			}
			return gofs.ErrIsDir
		}
		if dest.Ino == source.Ino {
			if err := darwinNoop(from, oldName, src); err != nil {
				return err
			}
			return darwinNoop(to, newName, dst)
		}
	}
	// XNU can permit a spelling change even with RENAME_EXCL. Never use a
	// pair of unlocked leaf stats as proof that two spellings are distinct.
	if parent.Ino == other.Ino && !darwinDistinct(oldName, newName) {
		return gofs.ErrNotSupported
	}
	if canceled := ctx.Err(); canceled != nil {
		return backend.ContextError(ctx, "Rename", src, canceled)
	}
	err = darwinRename(from, oldName, to, newName, opts.Replace)
	if err == nil {
		*success = gofs.EffectApplied
		return nil
	}
	if opts.Replace && err == syscall.EEXIST {
		return &gofs.OpError{Op: "Rename", Path: src, Stage: "replace", Code: gofs.ErrNotEmpty, Effect: gofs.EffectNone, Err: err}
	}
	return changeFailure("Rename", src, "rename", err)
}

// @ requires parent != nil && len(name) < localPathMax
func darwinNoop(parent *os.File, name string, p gofs.Path) error {
	if err := darwinRenameAccess(parent, name); err != nil {
		return darwinLookup("Rename", p, "access", err)
	}
	return nil
}
