//go:build gofs_mounts

package gofs

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pathrs "github.com/cyphar/filepath-securejoin/pathrs-lite"
)

// Force the pinned reopen path even on kernels with OPENAT2_REGULAR.
func TestOpenLocalMountsOverlayCopyUp(t *testing.T) {
	work := os.Getenv("GOFS_MOUNT_DIR")
	if work == "" {
		t.Fatal("mount fixtures required: run just test-mounts")
	}
	dir := filepath.Join(work, "overlay")
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := openLocalStream(context.Background(), root, MustPath("/seed"),
		OpenOptions{Write: true, Append: true}, withoutRegularFlag, pathrs.Reopen)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString("-updated")
	if closeErr := f.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	for path, want := range map[string]string{
		"tmpfs/lower/seed": "original",
		"overlay/seed":     "original-updated",
	} {
		data, err := os.ReadFile(filepath.Join(work, path))
		if err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v, want %q", path, data, err, want)
		}
	}
}
