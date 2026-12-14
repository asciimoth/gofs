package gofs_test

import (
	"bytes"
	"context"
	"io"
	"sync"
	"testing"

	"github.com/asciimoth/gofs"
)

var ctx = context.Background()
var filePath = gofs.MustPath("/file")

func openFile(t *testing.T, v gofs.FS, opts gofs.OpenOptions) gofs.File {
	t.Helper()
	f, err := v.Open(ctx, filePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	ownHandle(t, f)
	return f
}

func writeBytes(t *testing.T, f gofs.File, data []byte) {
	t.Helper()
	before := bytes.Clone(data)
	if n, err := f.Write(data); n != len(data) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if !bytes.Equal(data, before) {
		t.Fatalf("Write changed its input from %x to %x", before, data)
	}
}

// Read one byte beyond the expected content to distinguish EOF from
// excess data without reading forever if a broken cursor repeats bytes.
func checkRemaining(t *testing.T, f gofs.File, want string) {
	t.Helper()
	got, err := io.ReadAll(io.LimitReader(f, int64(len(want))+1))
	if err != nil || string(got) != want {
		t.Fatalf("remaining bytes = %q, %v, want %q followed by EOF", got, err, want)
	}
}

// Allow tests to close a handle early while keeping cleanup on failure.
func ownHandle(t *testing.T, h io.Closer) func() {
	t.Helper()
	release := sync.OnceFunc(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}
