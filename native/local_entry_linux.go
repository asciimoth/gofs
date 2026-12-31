package native

import (
	"context"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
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
		return gofs.LinkTarget{}, localFailure("Readlink", p, "read link", err, gofs.EffectNone)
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
	return readLocalLink(fd, "")
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> fd != nil && name == "" && ctx != nil && len(p.value) > 0 && localSentinels()
func (v *localFS) selectLocalEntry(ctx context.Context, op string, p gofs.Path /*@ , ghost q perm @*/) (fd *os.File, name string, err error) {
	fd, err = v.selectPathFD(ctx, op, p, linuxLstatFlags /*@ , q @*/)
	return fd, "", err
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
	return localFailure(op, p, "update", err, localMutationEffect(err, 0))
}
