//go:build linux || (darwin && !ios)

package native

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

type localStreamCase struct {
	name  string
	opts  gofs.OpenOptions
	flags int
	want  error
}

// Keep the expected kernel access independent of localAccessFlags.
// Linux also exercises these modes after unlinking a pinned file.
var localStreamModes = []localStreamCase{
	{"read-only", gofs.OpenOptions{Read: true}, unix.O_RDONLY, nil},
	{"write-append", gofs.OpenOptions{Write: true, Append: true}, unix.O_WRONLY | unix.O_APPEND, nil},
	{"read-write", gofs.OpenOptions{Read: true, Write: true}, unix.O_RDWR, nil},
	{"write-only", gofs.OpenOptions{Write: true}, unix.O_WRONLY, nil},
	{"read-write-append", gofs.OpenOptions{Read: true, Write: true, Append: true}, unix.O_RDWR | unix.O_APPEND, nil},
}

func checkStreamDescriptor(t *testing.T, f *os.File, want int) {
	t.Helper()
	// Calling Fd can itself switch a file back to blocking mode.
	conn, err := f.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var descriptor, status int
	var flagErr error
	err = conn.Control(func(fd uintptr) {
		descriptor, flagErr = unix.FcntlInt(fd, unix.F_GETFD, 0)
		if flagErr == nil {
			status, flagErr = unix.FcntlInt(fd, unix.F_GETFL, 0)
		}
	})
	if err != nil || flagErr != nil {
		t.Fatal(err, flagErr)
	}
	const mask = unix.O_ACCMODE | unix.O_APPEND | unix.O_NONBLOCK
	if descriptor&unix.FD_CLOEXEC == 0 || status&mask != want {
		t.Fatalf("descriptor flags %#x, status %#x, want close-on-exec and access %#x", descriptor, status, want)
	}
}

// Inspect the actual kernel grant. A wrapper that denies Read or Write
// can otherwise mask an unnecessarily privileged descriptor.
func TestLocalStreamDescriptorFlags(t *testing.T) {
	for _, tc := range localStreamModes {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			testfs.OwnHandle(t, dir)
			view, err := OpenLocalFromFile(dir, LocalOptions{})
			if err != nil {
				t.Fatal(err)
			}
			testfs.OwnHandle(t, view)
			for _, create := range []bool{true, false} {
				opts := tc.opts
				opts.Create, opts.Exclusive = create, create
				f := testfs.OpenFile(t, view, opts)
				checkStreamDescriptor(t, f.(*localFile).file, tc.flags)
			}
		})
	}
}
