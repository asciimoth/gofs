package gofs

import "golang.org/x/sys/windows"

var (
	desktopFolder   = windows.FOLDERID_Desktop
	documentsFolder = windows.FOLDERID_Documents
	downloadsFolder = windows.FOLDERID_Downloads
)

func userFolder(id *windows.KNOWNFOLDERID, fallback string) (Path, error) {
	// Request the current (possibly redirected) path even if the folder
	// is missing or offline. Never request creation or initialization.
	dir, err := windows.KnownFolderPath(id, windows.KF_FLAG_DONT_VERIFY)
	if err != nil {
		return underHome(fallback)
	}
	return winUserDir(dir)
}
