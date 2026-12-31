//go:build !ios

package native

import (
	"context"
	"errors"
	"os"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> result == Info{}
// @ ensures err == nil ==> KindFile <= result.Kind && result.Kind <= KindOther
// @ ensures result.SizeKnown ==> result.Kind == KindFile && result.Size >= 0
func (v *localFS) Lstat(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (result gofs.Info, err error) {
	fd, name, err := v.selectLocalEntry(ctx, "Lstat", p /*@ , q @*/)
	if err != nil {
		return gofs.Info{}, err
	}
	info, err := statLocalAt(fd, name)
	if err = joinLocalClose(err, fd); err != nil {
		return gofs.Info{}, darwinLookup("Lstat", p, "lookup", err)
	}
	return info, nil
}

// Empty name is an already selected descriptor. Every other operand is
// one basename, including those obtained by Readdirnames.
//
// @ requires dir != nil
// @ preserves acc(ids)
// @ ensures err != nil ==> info == Info{}
// @ ensures err == nil ==> KindFile <= info.Kind && info.Kind <= KindOther && info.ModeKnown
// @ ensures info.SizeKnown ==> info.Kind == KindFile && info.Size >= 0
func statLocalOnThread(dir *os.File, name string, ids *localIDs) (info gofs.Info, err error) {
	if len(name) >= localPathMax {
		return gofs.Info{}, syscall.ENAMETOOLONG
	}
	// Readdirnames bypasses darwinParent. Never return a listing entry
	// that the same view would reject as an invalid lookup operand.
	if !utf8.ValidString(name) {
		// @ establishLocalSentinels()
		return gofs.Info{}, gofs.ErrInvalidName
	}
	st, err := darwinStat(dir, name)
	if err != nil {
		return gofs.Info{}, err
	}
	return darwinInfo(st, ids), nil
}

// @ preserves acc(ids)
// @ ensures KindFile <= info.Kind && info.Kind <= KindOther && info.ModeKnown
// @ ensures (info.Kind == KindFile) == (uint32(st.Mode)&unix.S_IFMT == unix.S_IFREG)
// @ ensures info.SizeKnown == (info.Kind == KindFile && st.Size >= 0)
// @ ensures info.SizeKnown ==> info.Size == st.Size
// @ ensures info.Owner.Set == (old(ids.authority) != "") && info.Group.Set == info.Owner.Set
// @ ensures info.Owner.Set ==> info.Owner.Value.Authority == old(ids.authority) && info.Owner.Value.Scheme == "unix-uid"
// @ ensures info.Group.Set ==> info.Group.Value.Authority == old(ids.authority) && info.Group.Value.Scheme == "unix-gid"
// @ ensures info.ModTimeKnown ==> 0 <= st.Mtim.Nsec && st.Mtim.Nsec < 1000000000
func darwinInfo(st unix.Stat_t, ids *localIDs) (info gofs.Info) {
	kind, mode := localMode(uint32(st.Mode))
	i := gofs.Info{Kind: kind, Mode: mode, ModeKnown: true}
	if kind == gofs.KindFile && st.Size >= 0 {
		i.Size, i.SizeKnown = st.Size, true
	}
	if st.Mtim.Nsec >= 0 && st.Mtim.Nsec < 1000000000 {
		mt := time.Unix(st.Mtim.Sec, st.Mtim.Nsec)
		if st.Mtim.Sec < 0 || !mt.Before(time.Unix(0, 0)) {
			i.ModTime, i.ModTimeKnown = mt, true
		}
	}
	if ids.authority != "" {
		i.Owner = ids.uid.principal(ids.authority, "unix-uid", st.Uid)
		i.Group = ids.gid.principal(ids.authority, "unix-gid", st.Gid)
	}
	return i
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> target == LinkTarget{}
func (v *localFS) Readlink(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (target gofs.LinkTarget, err error) {
	fd, name, err := v.selectLocalEntry(ctx, "Readlink", p /*@ , q @*/)
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	if name == "" {
		err = gofs.ErrNotSymlink
	} else {
		target, err = readLocalLink(fd, name)
		if err == syscall.EINVAL {
			// EINVAL alone does not establish the entry's kind.
			info, lookupErr := statLocalOnThread(fd, name, &localIDs{})
			if lookupErr != nil {
				err = errors.Join(err, lookupErr)
			} else if !info.IsSymlink() {
				err = &gofs.OpError{Op: "Readlink", Path: p, Stage: "read link", Code: gofs.ErrNotSymlink, Err: err, Effect: gofs.EffectNone}
			}
		}
	}
	if err = joinLocalClose(err, fd); err != nil {
		// A confirmed non-link already carries the operation and cause.
		// A separate close failure instead yields a join with no single code.
		if _, classified := err.(*gofs.OpError); classified {
			return gofs.LinkTarget{}, err
		}
		return gofs.LinkTarget{}, darwinLookup("Readlink", p, "read link", err)
	}
	return target, nil
}

// @ requires localSentinels()
func metadataResult(op string, p gofs.Path, err error) error {
	if err == nil {
		return nil
	}
	switch err {
	case gofs.ErrNotSupported, syscall.ENOTSUP, syscall.ENOSYS, syscall.EOPNOTSUPP:
		return &gofs.OpError{Op: op, Path: p, Stage: "update", Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: err}
	case syscall.ENOENT, syscall.ENAMETOOLONG:
		return darwinLookup(op, p, "update", err)
	}
	return localFailure(op, p, "update", err, localMutationEffect(err, 0))
}
