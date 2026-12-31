//go:build linux || (darwin && !ios)

package native

import (
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// statLocalAt samples metadata and its UID/GID authority on one thread.
// An empty name selects the descriptor itself. Directory iteration passes
// one basename supplied by Readdirnames and inspects the literal child.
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

// Unix st_mode and Go FileMode use different encodings for all but rwx.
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

// @ ensures ok == (mode &^ (0777 | os.ModeSetuid | os.ModeSetgid | os.ModeSticky) == 0)
func localPermissionBits(mode gofs.Mode) (bits uint32, ok bool) {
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
