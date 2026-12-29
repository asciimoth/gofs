package native_test

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

func TestWindowsDeletedDirectory(t *testing.T) {
	checkWindowsDeletedDirectory(t, t.TempDir())
}

func checkWindowsDeletedDirectory(t *testing.T, host string) {
	root := filepath.VolumeName(host) + `\`
	path, err := windows.UTF16PtrFromString(root)
	windowsResult(t, err, nil)
	var flags uint32
	var name [32]uint16
	windowsResult(t, windows.GetVolumeInformation(path, nil, 0, nil, nil, &flags, &name[0], uint32(len(name))), nil)
	fs := windows.UTF16ToString(name[:])
	const posixUnlink = 0x400
	canUnlink := !windowsOnWine() && windows.GetDriveType(path) == windows.DRIVE_FIXED &&
		fs == "NTFS" && flags&posixUnlink != 0
	t.Logf("build %d, %s %s, flags %#x, POSIX removal=%t", windows.RtlGetVersion().BuildNumber, root, fs, flags, canUnlink)
	for _, mode := range []string{"ordinary", "deny-delete"} {
		t.Run(mode, func(t *testing.T) {
			base := filepath.Join(host, mode)
			dir := filepath.Join(base, "a")
			windowsResult(t, os.MkdirAll(dir, 0700), nil)
			parent := windowsView(t, base)
			if mode == "deny-delete" {
				// Exercise the refusal even on NTFS with POSIX disposition.
				name, err := windows.UTF16PtrFromString(dir)
				windowsResult(t, err, nil)
				h, err := windows.CreateFile(name, windows.FILE_LIST_DIRECTORY,
					windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
					windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
				windowsResult(t, err, nil)
				t.Cleanup(func() { windowsResult(t, windows.CloseHandle(h), nil) })
			}
			pending := lifetimeResult{cause: windows.STATUS_DELETE_PENDING}
			want := directoryLifetime{lookup: pending, mkdir: pending}
			if !canUnlink || mode == "deny-delete" {
				want = directoryLifetime{
					remove: lifetimeResult{cause: windows.STATUS_SHARING_VIOLATION},
					lookup: lifetimeResult{gofs.ErrNotExist, windows.STATUS_OBJECT_NAME_NOT_FOUND},
				}
			}
			want.check(t, parent, nil)
		})
	}
}
