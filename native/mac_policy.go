package native

import (
	"strings"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
)

// Darwin's PATH_MAX includes the C terminator. The backend accepts UTF-8
// components and leaves shorter volume-specific limits to the filesystem.
// The bound applies separately to each basename used in a component walk.
const darwinPathMax = 1024

// darwinName checks the additional platform constraints on one parsed name.
//
// @ ensures (err == nil) == (0 < len(name) && len(name) < darwinPathMax && utf8.ValidString(name))
func darwinName(name string) (err error) {
	// @ establishLocalSentinels()
	if len(name) >= darwinPathMax {
		return gofs.ErrNameTooLong
	}
	if len(name) == 0 || !utf8.ValidString(name) {
		return gofs.ErrInvalidName
	}
	return nil
}

// VOL_CAPABILITIES_INTERFACES, VOL_CAP_INT_RENAME_EXCL (sys/attr.h).
// A set capability without its validity bit conveys no guarantee.
const darwinRenameExcl = 0x00080000

// @ ensures ok == (valid & darwinRenameExcl != 0 && supported & darwinRenameExcl != 0)
func darwinCanExclude(valid, supported uint32) (ok bool) {
	// @ uint32BitBounds()
	return valid&darwinRenameExcl != 0 && supported&darwinRenameExcl != 0
}

// On a volume with ordinary Unicode normalization and optional case
// folding, two ASCII names that differ beyond case cannot be aliases.
// Decline ambiguous same-parent submissions. Occupied aliases and hard
// links are handled separately, without changing the directory.
// @ requires len(a) <= maxPathLen && len(b) <= maxPathLen
func darwinDistinct(a, b string) bool {
	// @ invariant 0 <= i && i <= len(a)
	for i := 0; i < len(a); i++ {
		if a[i] >= 128 {
			return false
		}
	}
	// @ invariant 0 <= i && i <= len(b)
	for i := 0; i < len(b); i++ {
		if b[i] >= 128 {
			return false
		}
	}
	return !strings.EqualFold(a, b)
}
