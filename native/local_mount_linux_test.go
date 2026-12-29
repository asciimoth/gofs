//go:build gofs_mounts

package native_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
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

// The mount runner sets umask 0027 before starting the test process.
// Inspect the host entry directly so Lstat cannot mask an incorrect mode.
func checkLocalDirectoryModes(t *testing.T, dir string) {
	t.Helper()
	v := localView(t, dir)
	defer localClose(t, v)
	for _, tc := range []struct {
		path     string
		security gofs.CreateSecurity
		want     os.FileMode
	}{
		{"/default", gofs.CreateSecurity{}, 0750},
		{"/default/explicit", gofs.CreateSecurity{Perm: gofs.WithMode(0737)}, 0710},
		{"/private", gofs.CreateSecurity{Access: gofs.OwnerOnly}, 0700},
		{"/private/limited", gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.WithMode(0500)}, 0500},
		{"/private/zero", gofs.CreateSecurity{Perm: gofs.WithMode(0)}, 0},
	} {
		if err := v.Mkdir(ctx, gofs.MustPath(tc.path), tc.security); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(filepath.Join(dir, tc.path))
		if err != nil {
			t.Fatal(err)
		}
		if !info.IsDir() || info.Mode().Perm() != tc.want {
			t.Errorf("Mkdir(%q) created %v, want directory with mode %04o", tc.path, info.Mode(), tc.want)
		}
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
			t.Run("deleted-directory", func(t *testing.T) { checkLinuxDeletedDirectory(t, dir) })
			t.Run("borrowed-directory", func(t *testing.T) {
				host := filepath.Join(dir, "borrowed")
				if err := os.Mkdir(host, 0700); err != nil {
					t.Fatal(err)
				}
				checkBorrowedListing(t, host, []string{"a", "b"}, 1, false)
			})
			checkLocalConformance(t, dir)
			checkLocalDirectoryModes(t, dir)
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

	t.Run("symlink-length", func(t *testing.T) {
		v := localView(t, filepath.Join(root, "ext4"))
		defer localClose(t, v)
		p := gofs.MustPath("/long-target")
		target := gofs.NewLinkTarget(strings.Repeat("x", 1024))
		err := v.CreateSymlink(ctx, p, target, gofs.SymlinkOptions{})
		requireLocalError(t, err, gofs.ErrInvalidLink)
		if !errors.Is(err, unix.ENAMETOOLONG) {
			t.Fatalf("lost native symlink error: %v", err)
		}
		if _, err := v.Lstat(ctx, p); !errors.Is(err, gofs.ErrNotExist) {
			t.Fatalf("failed creation left an entry: %v", err)
		}
	})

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
		testfs.WriteBytes(t, f, []byte("new"))
		localClose(t, f)
		if data, err := os.ReadFile(outside); err != nil || string(data) != "new" {
			t.Fatalf("hard link outside the view = %q, %v", data, err)
		}
	})

	t.Run("cross-mount", func(t *testing.T) {
		v := localView(t, filepath.Join(root, "tmpfs"))
		defer localClose(t, v)
		mount := gofs.MustPath("/ramfs")
		for _, replace := range []bool{false, true} {
			testfs.CheckMutation(t, v.Rename(ctx, mount, mount, gofs.RenameOptions{Replace: replace}), gofs.ErrPermission)
		}
		p := gofs.MustPath("/ramfs/new")
		opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: true, Coherent: true}
		f, err := v.Open(ctx, p, opts)
		if err != nil {
			t.Fatal(err)
		}
		testfs.WriteBytes(t, f, []byte("original"))
		localClose(t, f)

		for _, replace := range []bool{false, true} {
			dst := gofs.MustPath("/outside")
			err := v.Rename(ctx, p, dst, gofs.RenameOptions{Replace: replace})
			requireLocalError(t, err, gofs.ErrCrossDevice)
			if _, err := v.Lstat(ctx, dst); !errors.Is(err, gofs.ErrNotExist) {
				t.Fatalf("cross-mount destination: %v", err)
			}
			if info, err := v.Lstat(ctx, p); err != nil || info.Size != 8 {
				t.Fatalf("cross-mount source: %+v, %v", info, err)
			}
		}

		sub, err := v.Sub(ctx, mount)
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
