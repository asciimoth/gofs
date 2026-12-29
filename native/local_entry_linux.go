package native

import (
	"context"
	"math"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> target == LinkTarget{}
func (v *localFS) Readlink(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (target gofs.LinkTarget, err error) {
	fd, err := v.selectPathFD(ctx, "Readlink", p, linuxLstatFlags /*@ , q @*/)
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	target, err = readLocalTarget(fd)
	if err = joinLocalClose(err, fd); err != nil {
		return gofs.LinkTarget{}, linuxFailure("Readlink", p, "read link", err, gofs.EffectNone)
	}
	return target, nil
}

// An empty-path readlinkat on a non-link can report ENOENT. Inspect the
// pinned object first, then grow until the kernel returned the whole text.
//
// @ requires fd != nil
func readLocalTarget(fd *os.File) (gofs.LinkTarget, error) {
	info, err := statLocalOnThread(fd, "", &localIDs{})
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	if !info.IsSymlink() {
		return gofs.LinkTarget{}, gofs.ErrNotSymlink
	}
	// @ invariant 0 < size && size <= maxPathLen
	for size := 256; ; size *= 2 {
		buf, ok := fssupport.AllocateText(size)
		if !ok {
			return gofs.LinkTarget{}, gofs.ErrInvalidLink
		}
		n, err := linuxReadlink(fd, buf)
		if err != nil {
			return gofs.LinkTarget{}, err
		}
		if n < 0 || n > size {
			return gofs.LinkTarget{}, syscall.EIO
		}
		if n < size {
			raw, ok := fssupport.CopyText(buf[:n])
			if !ok {
				return gofs.LinkTarget{}, gofs.ErrInvalidLink
			}
			return gofs.NewLinkTarget(raw), nil
		}
		if size > math.MaxInt/2 {
			return gofs.LinkTarget{}, gofs.ErrInvalidLink
		}
	}
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> mode &^ (0777 | os.ModeSetuid | os.ModeSetgid | os.ModeSticky) == 0
func (v *localFS) Chmod(ctx context.Context, p gofs.Path, mode gofs.Mode /*@ , ghost q perm @*/) (err error) {
	// @ share err
	fd, err := v.selectPathFD(ctx, "Chmod", p, linuxLstatFlags /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "Chmod", p, gofs.EffectApplied, &err)
	bits, ok := linuxPermissionBits(mode)
	if !ok {
		return gofs.ErrNotSupported
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Chmod", p, err)
	}
	return metadataResult("Chmod", p, linuxChmod(fd, bits))
}

// @ ensures ok == (mode &^ (0777 | os.ModeSetuid | os.ModeSetgid | os.ModeSticky) == 0)
func linuxPermissionBits(mode gofs.Mode) (bits uint32, ok bool) {
	if mode&^(0777|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return 0, false
	}
	// @ goFileModeBounds(mode)
	// @ uint32BitBounds()
	bits = uint32(mode) & 0777
	if mode&os.ModeSetuid != 0 {
		bits |= unix.S_ISUID
	}
	if mode&os.ModeSetgid != 0 {
		bits |= unix.S_ISGID
	}
	if mode&os.ModeSticky != 0 {
		bits |= unix.S_ISVTX
	}
	return bits, true
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && (owner.Set || group.Set) && validPrincipal(owner) && validPrincipal(group)
func (v *localFS) Chown(ctx context.Context, p gofs.Path, owner, group gofs.OptionalPrincipal /*@ , ghost q perm @*/) (err error) {
	// @ share err
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if !backend.ValidOwnership(owner, group) {
		return gofs.ErrInvalidOptions
	}
	fd, err := v.selectPathFD(ctx, "Chown", p, linuxLstatFlags /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "Chown", p, gofs.EffectApplied, &err)
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Chown", p, err)
	}
	return metadataResult("Chown", p, linuxChown(fd, owner, group))
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
func (v *localFS) SetModTime(ctx context.Context, p gofs.Path, t time.Time /*@ , ghost q perm @*/) (err error) {
	// @ share err
	fd, err := v.selectPathFD(ctx, "SetModTime", p, linuxLstatFlags /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "SetModTime", p, gofs.EffectApplied, &err)
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "SetModTime", p, err)
	}
	return metadataResult("SetModTime", p, linuxSetTime(fd, t))
}

// Empty-path operations address the pinned object only. A missing syscall
// or an unmapped principal must never trigger a retry using the old name.
//
// @ requires localSentinels()
func metadataResult(op string, p gofs.Path, err error) error {
	if err == nil {
		return nil
	}
	switch err {
	case gofs.ErrNotSupported, syscall.EOPNOTSUPP, syscall.ENOSYS, syscall.EINVAL:
		return &gofs.OpError{Op: op, Path: p, Stage: "update", Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: err}
	}
	return linuxFailure(op, p, "update", err, linuxMutationEffect(err, 0))
}
