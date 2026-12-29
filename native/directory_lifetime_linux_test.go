package native_test

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/native"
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
			testfs.CheckMutation(t, err, nil)
			t.Cleanup(func() { testfs.CheckMutation(t, os.RemoveAll(host), nil) })
			testfs.CheckMutation(t, os.Mkdir(host+"/a", 0700), nil)
			parent := localView(t, host)
			testfs.OwnHandle(t, parent)
			if binding == "Sub" {
				want.check(t, parent, nil)
				return
			}
			dir, err := os.Open(host + "/a")
			testfs.CheckMutation(t, err, nil)
			closeDir := testfs.OwnHandle(t, dir)
			want.check(t, parent, func() gofs.FS {
				v, err := native.OpenLocalFromFile(dir, native.LocalOptions{})
				testfs.CheckMutation(t, err, nil)
				closeDir()
				return v
			})
		})
	}
}
