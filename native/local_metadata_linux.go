package native

import (
	"math"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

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
