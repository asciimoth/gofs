//go:build !ios

package native_test

import (
	"errors"
	"io"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

func TestDarwinDeletedDirectory(t *testing.T) {
	for _, mode := range []string{"writable", "deny-remove"} {
		t.Run(mode, func(t *testing.T) {
			host := localTempDir(t)
			testfs.CheckMutation(t, os.Mkdir(host+"/a", 0700), nil)
			testfs.CheckMutation(t, os.Mkdir(host+"/probe", 0700), nil)
			parent := localView(t, host)
			testfs.OwnHandle(t, parent)
			if mode == "deny-remove" {
				// Keep the child writable. A refused removal must leave
				// both the old cursor and its directory binding usable.
				testfs.CheckMutation(t, os.Chmod(host, 0500), nil)
				defer os.Chmod(host, 0700)
				if unix.Access(host, unix.W_OK) == nil {
					t.Skip("test credentials can bypass the parent write restriction")
				}
			}
			want := darwinLifetime(t, host+"/probe", mode == "deny-remove")
			want.check(t, parent, nil)
		})
	}
}

// Establish the volume's behavior on a separate directory using host calls.
// The public test must match the same native outcome, preserve the cause
// and never see the replacement, even via an already open cursor.
func darwinLifetime(t *testing.T, name string, denied bool) directoryLifetime {
	t.Helper()
	dir, err := os.Open(name)
	testfs.CheckMutation(t, err, nil)
	defer localClose(t, dir)
	missing := lifetimeResult{gofs.ErrNotExist, unix.ENOENT}
	want := directoryLifetime{lookup: missing}
	err = unix.Rmdir(name)
	if denied {
		if err != unix.EACCES && err != unix.EPERM {
			t.Fatalf("rmdir on a protected parent returned %v", err)
		}
		want.remove = lifetimeResult{gofs.ErrPermission, err}
		return want
	}
	if err == unix.EBUSY {
		want.remove = lifetimeResult{cause: err}
		return want
	}
	testfs.CheckMutation(t, err, nil)
	want.mkdir = missing
	names, err := dir.Readdirnames(1)
	if len(names) != 0 || err != io.EOF && !errors.Is(err, unix.ENOENT) {
		t.Fatalf("deleted native directory returned %q, %v", names, err)
	}
	if err != io.EOF {
		want.read = lifetimeResult{cause: unix.ENOENT}
	}
	fd, openErr := unix.Openat(int(dir.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if openErr == unix.ENOENT {
		want.reopen = missing
	} else {
		testfs.CheckMutation(t, openErr, nil)
		testfs.CheckMutation(t, unix.Close(fd), nil)
	}
	t.Logf("native deleted directory read=%v reopen=%v", err, openErr)
	return want
}
