package native

import (
	"context"
	"errors"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
)

func TestLinuxUnsupportedMetadataFlag(t *testing.T) {
	expectLocalFailure(t, metadataResult("Chown", gofs.Root(), syscall.EINVAL), gofs.ErrNotSupported, syscall.EINVAL, gofs.EffectNone)
}

func TestLinuxRetiredDescriptor(t *testing.T) {
	fd, err := os.CreateTemp(t.TempDir(), "file")
	if err != nil {
		t.Fatal(err)
	}
	// A successful release preserves the original error identity. A
	// second release must report both failures.
	if err := joinLocalClose(syscall.EIO, fd); err != syscall.EIO {
		t.Fatalf("release changed the original error: %v", err)
	}
	if err := joinLocalClose(syscall.EIO, fd); !errors.Is(err, syscall.EIO) || !errors.Is(err, os.ErrClosed) {
		t.Fatalf("lost a release or operation error: %v", err)
	}
	checkRetiredFile(t, fd, []byte("payload"))
	view := &localFS{root: fd}
	_, err = view.Sub(context.Background(), gofs.Root())
	expectLinuxFailure(t, err, nil, syscall.EBADF, gofs.EffectNone)
	expectLinuxFailure(t, view.Close(), gofs.ErrClosed, os.ErrClosed, gofs.EffectNone)
	if err := view.Close(); err != gofs.ErrClosed {
		t.Fatalf("repeat close = %v", err)
	}
}

func checkRetiredFile(t *testing.T, fd *os.File, data []byte) {
	t.Helper()
	ctx := context.Background()
	p := gofs.MustPath("/file")
	checkStage := func(err error, op, stage string) {
		t.Helper()
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Op != op || failure.Path != p || failure.Stage != stage {
			t.Fatalf("%s on retired descriptor: got %v, want path %q and stage %q", op, err, p, stage)
		}
	}
	f := &localFile{file: fd, path: p, read: true, write: true}
	if n, err := f.Read(make([]byte, 1)); n != 0 {
		t.Fatalf("read %d bytes from retired descriptor", n)
	} else {
		expectLinuxFailure(t, err, gofs.ErrClosed, os.ErrClosed, gofs.EffectNone)
		checkStage(err, "Read", "read")
	}
	size, err := f.Size(ctx)
	if size != 0 {
		t.Fatalf("Size on retired descriptor returned %d", size)
	}
	expectLinuxFailure(t, err, nil, syscall.EBADF, gofs.EffectNone)
	checkStage(err, "Size", "filesystem")
	err = f.Truncate(ctx, int64(len(data)))
	expectLinuxFailure(t, err, nil, os.ErrClosed, gofs.EffectUnknown)
	checkStage(err, "Truncate", "truncate")
	n, err := f.Write(data)
	if n != 0 {
		t.Fatalf("wrote %d bytes to retired descriptor", n)
	}
	expectLinuxFailure(t, err, nil, os.ErrClosed, gofs.EffectUnknown)
	checkStage(err, "Write", "write")
	err = f.Close()
	expectLinuxFailure(t, err, nil, os.ErrClosed, gofs.EffectUnknown)
	checkStage(err, "Close", "close")
	if f.path.IsValid() {
		t.Fatal("failed Close retained the file path")
	}
	if err := f.Close(); err != gofs.ErrClosed {
		t.Fatalf("repeat close = %v", err)
	}
	d := &localDir{file: fd}
	expectLinuxFailure(t, d.Close(), gofs.ErrClosed, os.ErrClosed, gofs.EffectNone)
	for _, canceled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(ctx)
		if canceled {
			cancel()
		}
		got, err := admitLocal(ctx, fd, p, gofs.OpenOptions{Write: true, Truncate: true})
		cancel()
		if got != nil || errors.Is(err, context.Canceled) != canceled {
			t.Fatalf("truncate (canceled %t) = %v, %v", canceled, got, err)
		}
		effect := gofs.EffectUnknown
		if canceled {
			effect = gofs.EffectNone
		}
		expectLinuxFailure(t, err, nil, os.ErrClosed, effect)
	}
	_, err = readLocalTarget(fd)
	if !errors.Is(err, syscall.EBADF) {
		t.Fatalf("readlink on retired fd: %v", err)
	}
}

func TestLinuxTimeOutsideTime32(t *testing.T) {
	if strconv.IntSize != 32 {
		t.Skip("requires a 32-bit timespec")
	}
	fd, err := os.CreateTemp(t.TempDir(), "time")
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	before, err := fd.Stat()
	if err != nil {
		t.Fatal(err)
	}
	for _, seconds := range []int64{-1<<31 - 1, 1 << 31} {
		if err := localSetTime(fd, "", time.Unix(seconds, 0)); err != gofs.ErrNotSupported {
			t.Fatalf("set seconds %d: %v", seconds, err)
		}
		if after, err := fd.Stat(); err != nil || !after.ModTime().Equal(before.ModTime()) {
			t.Fatalf("timestamp changed after refusal: %v, %v", after, err)
		}
	}
}
