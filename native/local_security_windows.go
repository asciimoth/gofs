package native

import (
	"context"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// Query the effective token on the creating OS thread. The default owner
// can be a group (for example Administrators), even for a user token.
func winPrivateDescriptor() (*windows.SECURITY_DESCRIPTOR, error) {
	token := windows.GetCurrentThreadEffectiveToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	var owner struct {
		SID   *windows.SID
		space [68]byte // SECURITY_MAX_SID_SIZE
	}
	var n uint32
	err = windows.GetTokenInformation(token, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner)), &n)
	if err != nil {
		return nil, err
	}
	return winOwnerDescriptor(user.User.Sid, owner.SID)
}

func winOwnerDescriptor(user, owner *windows.SID) (*windows.SECURITY_DESCRIPTOR, error) {
	if user == nil || owner == nil || !owner.Equals(user) {
		return nil, gofs.ErrNotSupported
	}
	sid := owner.String()
	if sid == "" {
		return nil, gofs.ErrNotSupported
	}
	// P blocks inherited grants. No ACE is inheritable: children have
	// their own independent creation policies.
	return windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;;FA;;;" + sid + ")")
}

func (s winSlot) create(policy gofs.CreateSecurity, req winRequest) (windows.Handle, error) {
	if policy.Perm.Set || policy.Owner.Set || policy.Group.Set {
		return 0, gofs.ErrNotSupported
	}
	if policy.Access == gofs.OwnerOnly {
		if s.flags&windows.FILE_PERSISTENT_ACLS == 0 {
			return 0, gofs.ErrNotSupported
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		sd, err := winPrivateDescriptor()
		if err != nil {
			// No create has been submitted, even if token inspection
			// failed with an unfamiliar native error.
			return 0, winHandleError("create security", err, false)
		}
		req.security = sd
	}
	req.disposition = windows.FILE_CREATE
	return winOpenAt(s.h, s.name, req)
}

func winPrincipal(sid *windows.SID) gofs.OptionalPrincipal {
	if sid != nil {
		if id := sid.String(); id != "" {
			return gofs.WithPrincipal(gofs.PrincipalID{Authority: "windows", Scheme: "windows-sid", ID: id})
		}
	}
	return gofs.OptionalPrincipal{}
}

// FILETIME counts 100 ns intervals since 1601. Split before converting
// to nanoseconds to avoid overflowing time.UnixNano outside 1678–2262.
const winEpoch = 11644473600
const winTicks = 10000000

func winInfo(h windows.Handle, protected bool) (gofs.Info, error) {
	kind, err := winType(h)
	if err != nil {
		return gofs.Info{}, err
	}
	info := gofs.Info{Kind: kind, MountProtected: protected}
	var stat windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &stat); err == nil {
		if size := winSize(stat); kind == gofs.KindFile && size >= 0 {
			info.Size, info.SizeKnown = size, true
		}
		ticks := uint64(stat.LastWriteTime.HighDateTime)<<32 | uint64(stat.LastWriteTime.LowDateTime)
		info.ModTime = time.Unix(int64(ticks/winTicks)-winEpoch, int64(ticks%winTicks)*100)
		info.ModTimeKnown = true
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION)
	if err == nil {
		if owner, _, err := sd.Owner(); err == nil {
			info.Owner = winPrincipal(owner)
		}
		if group, _, err := sd.Group(); err == nil {
			info.Group = winPrincipal(group)
		}
	}
	return info, nil
}

func (v *winView) Chmod(ctx context.Context, p gofs.Path, mode gofs.Mode) error {
	return v.run(ctx, "Chmod", p, gofs.Path{}, true, func(*winWalk) error { return gofs.ErrNotSupported })
}

func (v *winView) Chown(ctx context.Context, p gofs.Path, owner, group gofs.OptionalPrincipal) error {
	if !backend.ValidOwnership(owner, group) {
		return gofs.ErrInvalidOptions
	}
	return v.run(ctx, "Chown", p, gofs.Path{}, true, func(*winWalk) error { return gofs.ErrNotSupported })
}

func (v *winView) SetModTime(ctx context.Context, p gofs.Path, t time.Time) error {
	return v.run(ctx, "SetModTime", p, gofs.Path{}, true, func(w *winWalk) error {
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		sec := t.Unix()
		if sec < -winEpoch || sec >= (1<<63-1)/winTicks-winEpoch {
			return gofs.ErrNotSupported
		}
		ticks := (sec+winEpoch)*winTicks + int64(t.Nanosecond()/100)
		if ticks == 0 { // Windows interprets zero as "leave unchanged".
			return gofs.ErrNotSupported
		}
		ft := windows.Filetime{LowDateTime: uint32(ticks), HighDateTime: uint32(ticks >> 32)}
		h, err := winExisting(s.h, s.name, windows.FILE_WRITE_ATTRIBUTES, winShare)
		if err != nil {
			return err
		}
		w.hold(h)
		if err = w.check(); err != nil {
			return err
		}
		err = windows.SetFileTime(h, nil, nil, &ft)
		w.applied = err == nil
		return winHandleError("SetFileTime", err, true)
	})
}
