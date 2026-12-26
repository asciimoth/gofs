package gofs

import (
	"path"
	"strings"
)

// Split the optional drive before cleaning. The remaining path uses slashes.
func winHostVolume(s string) (byte, string, error) {
	// Reject NUL before cleaning can discard its component. This also
	// covers paths supplied by the working directory and user settings.
	if !validHostInput(s) {
		return 0, "", ErrInvalidPath
	}
	s = strings.ReplaceAll(s, `\`, "/")
	// The NT namespace prefix \??\ is not a name on the current drive.
	// Reject it before .. can remove it.
	if s == "/??" || strings.HasPrefix(s, "/??/") {
		return 0, "", ErrInvalidPath
	}
	if unc, ok := strings.CutPrefix(s, "//"); ok {
		// Reject device prefixes even when there is no path after them.
		server, _, _ := strings.Cut(unc, "/")
		if server == "." || server == "?" {
			return 0, "", ErrInvalidPath
		}
		return 0, "", ErrNotSupported
	}

	if !path.IsAbs(s) && len(s) >= 2 && s[1] == ':' {
		drive, _, err := winHostRoot(s[:2] + `\`)
		return drive, s[2:], err
	}
	return 0, s, nil
}

// Working directories and user directories must supply their own drive.
// filepath.IsAbs alone accepts malformed volumes such as \:\.
func winAbsoluteDir(dir string) (byte, string, error) {
	drive, rest, err := winHostVolume(dir)
	if err != nil {
		return 0, "", err
	}
	if drive == 0 || !path.IsAbs(rest) {
		return 0, "", ErrInvalidPath
	}
	return drive, rest, nil
}

func winUserDir(dir string) (Path, error) {
	drive, rest, err := winAbsoluteDir(dir)
	if err != nil {
		return Path{}, err
	}
	return winPathOnDrive(drive, rest)
}

// Keep the drive outside the path being cleaned. Even repeated .. at the
// root of a drive must stay on that drive.
func winFromHostPath(s string, getwd func() (string, error)) (Path, error) {
	drive, s, err := winHostVolume(s)
	if err != nil {
		return Path{}, err
	}
	if drive == 0 || !path.IsAbs(s) {
		dir, err := getwd()
		if err != nil {
			return Path{}, err
		}
		// Validate only the volume here. A rooted input discards the
		// working directory, and .. can remove individual components.
		current, base, err := winAbsoluteDir(dir)
		if err != nil {
			return Path{}, err
		}
		if drive != 0 && drive != current {
			return Path{}, ErrNotSupported
		}
		drive = current
		if !path.IsAbs(s) {
			s, err = joinHostParts(base, "/", s)
			if err != nil {
				return Path{}, err
			}
		}
	}
	return winPathOnDrive(drive, s)
}

func winPathOnDrive(drive byte, rooted string) (Path, error) {
	clean := path.Clean(rooted)
	if err := winVirtualNames(clean[1:]); err != nil {
		return Path{}, err
	}
	virtual, err := joinHostParts("/disk", string(drive), strings.TrimSuffix(clean, "/"))
	if err != nil {
		return Path{}, err
	}
	return ParsePath(virtual)
}

func winToHostPath(p Path) (string, error) {
	if p.IsRoot() {
		return "", ErrNotSupported
	}
	drive, suffix, _ := strings.Cut(p.String()[1:], "/")
	letter := winDriveLetter(drive)
	if letter == 0 {
		return "", ErrInvalidPath
	}
	if err := winVirtualNames(suffix); err != nil {
		return "", err
	}
	return string(letter) + `:\` + strings.ReplaceAll(suffix, "/", `\`), nil
}

// Both directions validate a clean, slash-separated suffix. Check each
// name before translating separators so a literal backslash stays invalid.
func winVirtualNames(suffix string) error {
	for suffix != "" {
		name, rest, _ := strings.Cut(suffix, "/")
		if err := winName(name, 0); err != nil {
			return err
		}
		suffix = rest
	}
	return nil
}
