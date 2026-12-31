package native_test

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func TestOpenLocalFromFilePreservesRejectedFileLock(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "locked")
	if err != nil {
		t.Fatal(err)
	}
	defer localClose(t, f)
	lock := unix.Flock_t{Type: unix.F_WRLCK}
	if err := unix.FcntlFlock(f.Fd(), unix.F_SETLK, &lock); err != nil {
		t.Fatal(err)
	}
	// An OFD query sees conflicts with this process's POSIX locks.
	// A second F_GETLK from the same process would ignore them.
	check := func() {
		t.Helper()
		query := unix.Flock_t{Type: unix.F_WRLCK}
		if err := unix.FcntlFlock(f.Fd(), unix.F_OFD_GETLK, &query); err != nil {
			t.Fatal(err)
		}
		if query.Type != unix.F_WRLCK {
			t.Fatal("process lock is missing")
		}
	}
	check()
	v, err := native.OpenLocalFromFile(f, native.LocalOptions{})
	if v != nil {
		t.Fatal("accepted a regular file")
	}
	requireLocalError(t, err, gofs.ErrNotDir)
	check()
}

const borrowSearchStage = "probe"
const borrowDirectoryFlags = unix.O_PATH
const borrowLinkFlags = unix.O_PATH | unix.O_NOFOLLOW

func borrowTestModes() []int { return []int{unix.O_RDONLY, unix.O_PATH} }
