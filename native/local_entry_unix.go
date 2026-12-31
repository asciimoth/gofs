//go:build linux || (darwin && !ios)

package native

import (
	"context"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

/*@ import "os" @*/

// Linux supplies a pinned descriptor and an empty name. Darwin supplies
// either the bound root or a parent and one literal child name.
//
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> mode &^ (0777 | os.ModeSetuid | os.ModeSetgid | os.ModeSticky) == 0
func (v *localFS) Chmod(ctx context.Context, p gofs.Path, mode gofs.Mode /*@ , ghost q perm @*/) (err error) {
	// @ share err
	fd, name, err := v.selectLocalEntry(ctx, "Chmod", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "Chmod", p, gofs.EffectApplied, &err)
	bits, ok := localPermissionBits(mode)
	if !ok {
		return gofs.ErrNotSupported
	}
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Chmod", p, err)
	}
	if err := localOwnershipSupport(fd); err != nil {
		return localCapabilityFailure("Chmod", p, "volume", err)
	}
	return metadataResult("Chmod", p, localChmod(fd, name, bits))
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
	fd, name, err := v.selectLocalEntry(ctx, "Chown", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "Chown", p, gofs.EffectApplied, &err)
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "Chown", p, err)
	}
	if err := localOwnershipSupport(fd); err != nil {
		return localCapabilityFailure("Chown", p, "volume", err)
	}
	return metadataResult("Chown", p, localChown(fd, name, owner, group))
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
func (v *localFS) SetModTime(ctx context.Context, p gofs.Path, t time.Time /*@ , ghost q perm @*/) (err error) {
	// @ share err
	fd, name, err := v.selectLocalEntry(ctx, "SetModTime", p /*@ , q @*/)
	if err != nil {
		return err
	}
	defer releaseChange(fd, "SetModTime", p, gofs.EffectApplied, &err)
	if err := ctx.Err(); err != nil {
		return backend.ContextError(ctx, "SetModTime", p, err)
	}
	return metadataResult("SetModTime", p, localSetTime(fd, name, t))
}
