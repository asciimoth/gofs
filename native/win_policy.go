package native

import "github.com/asciimoth/gofs"

// The synthetic namespace uses exact ASCII spelling even on a volume
// with case-insensitive lookup. Zero never selects a fallback drive.
//
// @ ensures letter == 0 || ('A' <= letter && letter <= 'Z')
// @ ensures letter != 0 ==> len(s) == 5 && s[:4] == "disk" && s[4] == letter
// @ ensures len(s) == 5 && s[:4] == "disk" && 'A' <= s[4] && s[4] <= 'Z' ==> letter == s[4]
func winDriveLetter(s string) (letter byte) {
	if len(s) != 5 || s[:4] != "disk" {
		return 0
	}
	if s[4] < 'A' || s[4] > 'Z' {
		return 0
	}
	return s[4]
}

// Only the drive root is ever opened by its host spelling. The suffix
// is passed unchanged to the literal component walk.
//
// @ requires ErrInvalidPath != nil && ErrNotSupported != nil
// @ ensures err != nil ==> letter == 0 && suffix == ""
// @ ensures err == nil ==> 'A' <= letter && letter <= 'Z'
// @ ensures err == nil ==> len(root) >= 3 && root[1] == ':' && root[2] == 92
// @ ensures err == nil ==> root[0] == letter || root[0] == letter + 32
// @ ensures err == nil ==> suffix == root[3:]
func winHostRoot(root string) (letter byte, suffix string, err error) {
	if len(root) < 2 {
		return 0, "", gofs.ErrInvalidPath
	}
	if root[0] == '\\' && root[1] == '\\' {
		if len(root) >= 4 {
			if (root[2] == '?' || root[2] == '.') && root[3] == '\\' {
				return 0, "", gofs.ErrInvalidPath
			}
		}
		return 0, "", gofs.ErrNotSupported
	}
	if len(root) < 3 {
		return 0, "", gofs.ErrInvalidPath
	}
	if root[1] != ':' || root[2] != '\\' {
		return 0, "", gofs.ErrInvalidPath
	}
	letter = root[0]
	if letter >= 'a' && letter <= 'z' {
		letter -= 'a' - 'A'
	}
	if letter < 'A' || letter > 'Z' {
		return 0, "", gofs.ErrInvalidPath
	}
	suffix = root[3:]
	err = winHostNames(suffix)
	if err != nil {
		return 0, "", err
	}
	return letter, suffix, nil
}

const (
	winLinkTag  = 0xa000000c
	winMountTag = 0xa0000003
)

// A reparse tag takes precedence over the directory attribute. Only plain
// directories may serve as intermediate components of a native walk.
//
// @ ensures (kind == KindDirectory) == (!reparse && directory)
// @ ensures (kind == KindFile) == (!reparse && !directory)
// @ ensures (kind == KindSymlink) == (reparse && (tag == winLinkTag || tag == winMountTag))
// @ ensures (kind == KindOther) == (reparse && tag != winLinkTag && tag != winMountTag)
func winKind(directory, reparse bool, tag uint32) (kind gofs.Kind) {
	if reparse {
		if tag == winLinkTag || tag == winMountTag {
			return gofs.KindSymlink
		}
		return gofs.KindOther
	}
	if directory {
		return gofs.KindDirectory
	}
	return gofs.KindFile
}
