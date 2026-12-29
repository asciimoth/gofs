package gofs_test

import (
	"os"
	"testing"

	"github.com/asciimoth/gofs"
	"golang.org/x/sys/unix"
)

func TestLocalDeletedDirectory(t *testing.T) {
	checkLinuxDeletedDirectory(t, t.TempDir())
}

func checkLinuxDeletedDirectory(t *testing.T, base string) {
	missing := lifetimeResult{gofs.ErrNotExist, unix.ENOENT}
	want := directoryLifetime{lookup: missing, read: lifetimeResult{cause: unix.ENOENT}, mkdir: missing}
	for _, binding := range []string{"Sub", "OpenLocalFromFile"} {
		t.Run(binding, func(t *testing.T) {
			host, err := os.MkdirTemp(base, "lifetime")
			checkMutation(t, err, nil)
			t.Cleanup(func() { checkMutation(t, os.RemoveAll(host), nil) })
			checkMutation(t, os.Mkdir(host+"/a", 0700), nil)
			parent := localView(t, host)
			ownHandle(t, parent)
			if binding == "Sub" {
				want.check(t, parent, nil)
				return
			}
			dir, err := os.Open(host + "/a")
			checkMutation(t, err, nil)
			closeDir := ownHandle(t, dir)
			want.check(t, parent, func() gofs.FS {
				v, err := gofs.OpenLocalFromFile(dir, gofs.LocalOptions{})
				checkMutation(t, err, nil)
				closeDir()
				return v
			})
		})
	}
}
