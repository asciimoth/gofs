package native

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/asciimoth/gofs"
)

// UserHomeDir converts [os.UserHomeDir] to a [gofs.Path] for the full local
// root (see [FromHostPath]). A missing or relative home gives [gofs.ErrInvalidPath].
// On Windows, user directories must include a drive and an absolute path.
// The User*Dir functions neither require nor create the selected directory.
func UserHomeDir() (gofs.Path, error) {
	home, err := hostHomeDir()
	if err != nil {
		return gofs.Path{}, err
	}
	return FromHostPath(home)
}

func hostHomeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("%w: %v", gofs.ErrInvalidPath, err)
	}
	if runtime.GOOS == "windows" {
		if _, _, err := winAbsoluteDir(home); err != nil {
			return "", err
		}
	} else if !filepath.IsAbs(home) {
		return "", gofs.ErrInvalidPath
	}
	return home, nil
}

// UserConfigDir returns the configuration base for the full local root.
// It uses XDG_CONFIG_HOME (default ~/.config), APPDATA on Windows, or
// ~/Library/Application Support on macOS.
func UserConfigDir() (gofs.Path, error) {
	return userBaseDir("XDG_CONFIG_HOME", ".config", "APPDATA", "Application Support")
}

// UserDataDir returns the application data base for the full local root.
// It uses XDG_DATA_HOME (default ~/.local/share), LOCALAPPDATA on Windows,
// or ~/Library/Application Support on macOS.
func UserDataDir() (gofs.Path, error) {
	return userBaseDir("XDG_DATA_HOME", ".local/share", "LOCALAPPDATA", "Application Support")
}

// UserStateDir returns the persistent state base for the full local root.
// It uses XDG_STATE_HOME (default ~/.local/state) or the same location as
// [UserDataDir] on Windows and macOS.
func UserStateDir() (gofs.Path, error) {
	return userBaseDir("XDG_STATE_HOME", ".local/state", "LOCALAPPDATA", "Application Support")
}

// UserCacheDir returns the cache base for the full local root. It uses
// XDG_CACHE_HOME (default ~/.cache), LOCALAPPDATA on Windows, or
// ~/Library/Caches on macOS.
func UserCacheDir() (gofs.Path, error) {
	return userBaseDir("XDG_CACHE_HOME", ".cache", "LOCALAPPDATA", "Caches")
}

func userBaseDir(xdg, fallback, windows, darwin string) (gofs.Path, error) {
	switch runtime.GOOS {
	case "windows":
		return winUserDir(os.Getenv(windows))
	case "darwin", "ios":
		return underHome("Library/" + darwin)
	default:
		if dir := os.Getenv(xdg); filepath.IsAbs(dir) {
			return FromHostPath(dir)
		}
		return underHome(fallback)
	}
}

// UserDesktopDir returns the Desktop path for the full local root.
//
// XDG systems use an absolute XDG_DESKTOP_DIR environment override, then the
// last valid assignment in user-dirs.dirs under [UserConfigDir], then ~/Desktop.
// The file must be a regular file of at most 1 MiB and may be reached
// through a symlink. Values are double-quoted absolute paths or paths
// starting with a $HOME component. A missing file selects the default.
// A read or close failure discards the settings and returns an error.
// This includes EOF before the reported size.
//
// Windows uses the current Known Folder without verifying its existence
// and falls back to ~/Desktop if the query fails. An unsupported location
// returned by a successful query gives a conversion error. macOS uses ~/Desktop.
func UserDesktopDir() (gofs.Path, error) {
	return userFolder(desktopFolder, "Desktop")
}

// UserDocumentsDir is like [UserDesktopDir] for Documents (XDG_DOCUMENTS_DIR).
func UserDocumentsDir() (gofs.Path, error) {
	return userFolder(documentsFolder, "Documents")
}

// UserDownloadsDir is like [UserDesktopDir] for Downloads (XDG_DOWNLOAD_DIR).
func UserDownloadsDir() (gofs.Path, error) {
	return userFolder(downloadsFolder, "Downloads")
}

func underHome(suffix string) (gofs.Path, error) {
	home, err := hostHomeDir()
	if err != nil {
		return gofs.Path{}, err
	}
	// Let FromHostPath check the raw prefix and NUL before cleaning.
	dir, err := joinHostParts(home, "/", suffix)
	if err != nil {
		return gofs.Path{}, err
	}
	return FromHostPath(dir)
}
