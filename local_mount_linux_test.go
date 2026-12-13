//go:build gofs_mounts

package gofs_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asciimoth/gofs"
	"golang.org/x/sys/unix"
)

func requireMountType(t *testing.T, path string, magic uint) {
	t.Helper()
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		t.Fatal(err)
	}
	if uint(st.Type) != magic {
		t.Fatalf("statfs(%q) type = %#x, want %#x", path, st.Type, magic)
	}
}

func TestOpenLocalMounts(t *testing.T) {
	root := os.Getenv("GOFS_MOUNT_DIR")
	if root == "" {
		t.Fatal("mount fixtures required: run just test-mounts")
	}
	for _, tc := range []struct {
		name  string
		magic uint
	}{
		{"ext4", unix.EXT4_SUPER_MAGIC},
		{"xfs", unix.XFS_SUPER_MAGIC},
		{"btrfs", unix.BTRFS_SUPER_MAGIC},
		{"tmpfs", unix.TMPFS_MAGIC},
		{"tmpfs/ramfs", unix.RAMFS_MAGIC},
		{"overlay", unix.OVERLAYFS_SUPER_MAGIC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, tc.name)
			requireMountType(t, dir, tc.magic)
			checkLocalStreamContracts(t, dir)
			checkLocalNestedCreate(t, dir)
			checkLocalIndependentAppenders(t, dir)
			// The append workload creates /file with the default mode 0666.
			// The mount runner starts this process with umask 0027.
			info, err := os.Stat(filepath.Join(dir, "file"))
			if err != nil {
				t.Fatal(err)
			}
			if got := info.Mode().Perm(); got != 0640 {
				t.Errorf("created mode = %04o, want 0640", got)
			}
		})
	}

	t.Run("bind-mount-and-hard-link", func(t *testing.T) {
		// tmpfs/shared is a bind mount of ext4/shared. The other name
		// of this file is outside both the view and the mounted subtree.
		outside := filepath.Join(root, "ext4", "outside")
		if err := os.WriteFile(outside, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(outside, filepath.Join(root, "ext4", "shared", "alias")); err != nil {
			t.Fatal(err)
		}
		v := localView(t, filepath.Join(root, "tmpfs"))
		defer localClose(t, v)
		f, err := v.Open(ctx, gofs.MustPath("/shared/alias"), gofs.OpenOptions{Write: true})
		if err != nil {
			t.Fatal(err)
		}
		writeBytes(t, f, []byte("new"))
		localClose(t, f)
		if data, err := os.ReadFile(outside); err != nil || string(data) != "new" {
			t.Fatalf("hard link outside the view = %q, %v", data, err)
		}
	})

	t.Run("cross-mount", func(t *testing.T) {
		v := localView(t, filepath.Join(root, "tmpfs"))
		defer localClose(t, v)
		p := gofs.MustPath("/ramfs/new")
		opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: true, Coherent: true}
		f, err := v.Open(ctx, p, opts)
		if err != nil {
			t.Fatal(err)
		}
		writeBytes(t, f, []byte("original"))
		localClose(t, f)

		sub, err := v.Sub(ctx, gofs.MustPath("/ramfs"))
		if err != nil {
			t.Fatal(err)
		}
		defer localClose(t, sub)
		f, err = sub.Open(ctx, gofs.MustPath("/new"), opts)
		if f != nil {
			t.Fatal("exclusive collision returned a handle")
		}
		requireLocalError(t, err, gofs.ErrExist)
		f, err = v.Open(ctx, p, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
		if err != nil {
			t.Fatal(err)
		}
		localClose(t, f)
		if info, err := sub.Lstat(ctx, gofs.MustPath("/new")); err != nil || !info.SizeKnown || info.Size != 0 {
			t.Fatalf("after truncate: %+v, %v", info, err)
		}
	})
}
