package native

import (
	"math"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// statLocalAt samples metadata and its UID/GID authority on one thread.
// An empty name selects the descriptor itself. Directory iteration passes
// one basename supplied by getdents and inspects the literal child.
//
// @ requires dir != nil
// @ ensures err != nil ==> info == Info{}
// @ ensures err == nil ==> KindFile <= info.Kind && info.Kind <= KindOther
// @ ensures info.SizeKnown ==> info.Kind == KindFile && info.Size >= 0
func statLocalAt(dir *os.File, name string) (info gofs.Info, err error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	return statLocalOnThread(dir, name, &localIDs{authority: localAuthority()})
}

// A cursor only needs the last decimal UID and GID spellings. The caller
// refreshes authority on the thread that will inspect each batch.
type localIDs struct {
	authority string
	uid, gid  localID
}

type localID struct {
	number uint32
	text   string
}

// The caller keeps the thread that supplied authority until stat completes.
//
// @ requires dir != nil
// @ preserves acc(ids)
// @ ensures err != nil ==> info == Info{}
// @ ensures err == nil ==> KindFile <= info.Kind && info.Kind <= KindOther
// @ ensures info.SizeKnown ==> info.Kind == KindFile && info.Size >= 0
func statLocalOnThread(dir *os.File, name string, ids *localIDs) (info gofs.Info, err error) {
	if len(name) >= syscall.PathMax {
		return gofs.Info{}, syscall.ENAMETOOLONG
	}
	st, err := localStat(dir, name)
	if err != nil {
		return gofs.Info{}, err
	}
	// @ establishLocalSentinels()
	return localInfo(st, ids)
}

// @ requires 0 <= st.Size && ErrNotSupported != nil
// @ preserves acc(ids)
// @ ensures (err == nil) == (st.Mask&unix.STATX_TYPE != 0)
// @ ensures err != nil ==> info == Info{}
// @ ensures err == nil ==> KindFile <= info.Kind && info.Kind <= KindOther
// @ ensures (info.Kind == KindFile) == (err == nil && uint32(st.Mode)&unix.S_IFMT == unix.S_IFREG)
// @ ensures info.Owner.Set == (err == nil && old(ids.authority) != "" && st.Mask&unix.STATX_UID != 0)
// @ ensures info.Group.Set == (err == nil && old(ids.authority) != "" && st.Mask&unix.STATX_GID != 0)
// @ ensures info.Owner.Set ==> info.Owner.Value.Authority == old(ids.authority) && info.Owner.Value.Scheme == "unix-uid"
// @ ensures info.Group.Set ==> info.Group.Value.Authority == old(ids.authority) && info.Group.Value.Scheme == "unix-gid"
// @ ensures info.ModeKnown == (err == nil && st.Mask&unix.STATX_MODE != 0)
// @ ensures info.SizeKnown == (info.Kind == KindFile && st.Mask&unix.STATX_SIZE != 0 && st.Size <= math.MaxInt64)
// @ ensures info.SizeKnown ==> 0 <= info.Size && uint64(info.Size) == st.Size
// @ ensures info.ModTimeKnown ==> st.Mask&unix.STATX_MTIME != 0 && st.Mtime.Nsec < 1000000000
func localInfo(st unix.Statx_t, ids *localIDs) (info gofs.Info, err error) {
	// @ uint32BitBounds()
	if st.Mask&unix.STATX_TYPE == 0 {
		return gofs.Info{}, gofs.ErrNotSupported
	}
	kind, mode := localMode(uint32(st.Mode))
	i := gofs.Info{Kind: kind}
	if st.Mask&unix.STATX_MODE != 0 {
		i.Mode, i.ModeKnown = mode, true
	}
	if st.Mask&unix.STATX_MTIME != 0 && st.Mtime.Nsec < 1000000000 {
		mt := time.Unix(st.Mtime.Sec, int64(st.Mtime.Nsec))
		// Near MaxInt64, Unix seconds can overflow time.Time's internal epoch.
		if st.Mtime.Sec < 0 || !mt.Before(time.Unix(0, 0)) {
			i.ModTime, i.ModTimeKnown = mt, true
		}
	}
	if kind == gofs.KindFile && st.Mask&unix.STATX_SIZE != 0 && st.Size <= math.MaxInt64 {
		i.Size, i.SizeKnown = int64(st.Size), true
	}
	if ids.authority != "" {
		if st.Mask&unix.STATX_UID != 0 {
			i.Owner = ids.uid.principal(ids.authority, "unix-uid", st.Uid)
		}
		if st.Mask&unix.STATX_GID != 0 {
			i.Group = ids.gid.principal(ids.authority, "unix-gid", st.Gid)
		}
	}
	return i, nil
}

// Linux st_mode and Go FileMode use different encodings for all but rwx.
//
// @ ensures KindFile <= kind && kind <= KindOther
// @ ensures (kind == KindFile) == (bits & unix.S_IFMT == unix.S_IFREG)
// @ ensures (kind == KindDirectory) == (bits & unix.S_IFMT == unix.S_IFDIR)
// @ ensures (kind == KindSymlink) == (bits & unix.S_IFMT == unix.S_IFLNK)
func localMode(bits uint32) (kind gofs.Kind, result gofs.Mode) {
	// @ uint32BitBounds()
	mode := gofs.Mode(bits & 0777)
	if bits&unix.S_ISUID != 0 {
		mode |= os.ModeSetuid
	}
	if bits&unix.S_ISGID != 0 {
		mode |= os.ModeSetgid
	}
	if bits&unix.S_ISVTX != 0 {
		mode |= os.ModeSticky
	}
	switch bits & unix.S_IFMT {
	case unix.S_IFREG:
		return gofs.KindFile, mode
	case unix.S_IFDIR:
		return gofs.KindDirectory, mode | os.ModeDir
	case unix.S_IFLNK:
		return gofs.KindSymlink, mode | os.ModeSymlink
	case unix.S_IFBLK:
		return gofs.KindOther, mode | os.ModeDevice
	case unix.S_IFCHR:
		return gofs.KindOther, mode | os.ModeDevice | os.ModeCharDevice
	case unix.S_IFIFO:
		return gofs.KindOther, mode | os.ModeNamedPipe
	case unix.S_IFSOCK:
		return gofs.KindOther, mode | os.ModeSocket
	default:
		return gofs.KindOther, mode | os.ModeIrregular
	}
}

// @ preserves acc(last)
// @ ensures p.Set && p.Value.Authority == authority && p.Value.Scheme == scheme
// @ ensures last.number == id && last.text == p.Value.ID
func (last *localID) principal(authority, scheme string, id uint32) (p gofs.OptionalPrincipal) {
	if last.number != id || last.text == "" {
		last.number = id
		last.text = strconv.FormatUint(uint64(id), 10)
	}
	return gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: authority, Scheme: scheme, ID: last.text}}
}
