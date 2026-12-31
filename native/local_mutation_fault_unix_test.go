//go:build linux || (darwin && !ios)

package native

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/asciimoth/gofs"
)

func TestLocalCapabilityFailure(t *testing.T) {
	p := gofs.MustPath("/parent/entry")
	for _, tc := range []struct{ cause, code error }{
		{syscall.ENOENT, nil}, {syscall.ENOTDIR, nil}, {syscall.EIO, nil},
		{syscall.EACCES, gofs.ErrPermission},
		{syscall.ENOSYS, gofs.ErrNotSupported}, {syscall.ENOTSUP, gofs.ErrNotSupported},
		{syscall.EOPNOTSUPP, gofs.ErrNotSupported}, {gofs.ErrNotSupported, gofs.ErrNotSupported},
		{errors.Join(syscall.ENOTSUP, syscall.EIO), nil},
	} {
		err := localCapabilityFailure("Rename", p, "volume", tc.cause)
		expectLocalFailure(t, err, tc.code, tc.cause, gofs.EffectNone)
		if err.Op != "Rename" || err.Path != p || err.Stage != "volume" {
			t.Fatalf("lost capability diagnostic: %v", err)
		}
	}
}

// Compare each native outcome with and without an independent failure
// closing the selected directory after the syscall.
var mutationFailures = []struct {
	errno syscall.Errno
	code  error
}{
	{0, nil}, {syscall.EEXIST, gofs.ErrExist}, {syscall.ENOTEMPTY, gofs.ErrNotEmpty},
	{syscall.EXDEV, gofs.ErrCrossDevice}, {syscall.ENOSYS, gofs.ErrNotSupported},
	{syscall.ENOTSUP, gofs.ErrNotSupported}, {syscall.EOPNOTSUPP, gofs.ErrNotSupported}, {syscall.EROFS, gofs.ErrPermission},
	{syscall.EPERM, gofs.ErrPermission}, {syscall.EACCES, gofs.ErrPermission},
	{syscall.ENOENT, gofs.ErrNotExist}, {syscall.ENOTDIR, gofs.ErrNotDir},
	{syscall.EISDIR, gofs.ErrIsDir}, {syscall.ENAMETOOLONG, gofs.ErrNameTooLong},
	{syscall.EINVAL, nil}, {syscall.EIO, nil},
}

func TestLocalMutationFailures(t *testing.T) {
	for i := range mutationFailures {
		checkLocalMutationFailure(t, byte(i), false)
		checkLocalMutationFailure(t, byte(i), true)
	}
	fd, err := os.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	if err := fd.Close(); err != nil {
		t.Fatal(err)
	}
	releaseChange(fd, "Rename", gofs.Root(), gofs.EffectNone, &err)
	expectLocalFailure(t, err, nil, os.ErrClosed, gofs.EffectNone)
}

func FuzzLocalMutationFailures(f *testing.F) {
	for i := range mutationFailures {
		f.Add(byte(i), true)
		f.Add(byte(i), false)
	}
	f.Fuzz(checkLocalMutationFailure)
}

func checkLocalMutationFailure(t *testing.T, index byte, cleanup bool) {
	t.Helper()
	tc := mutationFailures[int(index)%len(mutationFailures)]
	effect := gofs.EffectApplied
	var err error
	if tc.errno != 0 {
		err = changeFailure("Rename", gofs.Root(), "submit", tc.errno)
		effect = gofs.EffectNone
		if tc.code == nil {
			effect = gofs.EffectUnknown
		}
		expectLocalFailure(t, err, tc.code, tc.errno, effect)
	}
	if cleanup {
		fd, openErr := os.Open(".")
		if openErr != nil {
			t.Fatal(openErr)
		}
		if closeErr := fd.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		releaseChange(fd, "Rename", gofs.Root(), gofs.EffectApplied, &err)
		expectLocalFailure(t, err, nil, os.ErrClosed, effect)
		if tc.errno != 0 && !errors.Is(err, tc.errno) {
			t.Fatalf("lost cause %v in %v", tc.errno, err)
		}
	}
	checkBoth := tc.code == gofs.ErrNotSupported || tc.errno == syscall.EPERM || tc.errno == syscall.EIO
	if checkBoth {
		expectLocalFailure(t, metadataResult("Chown", gofs.Root(), tc.errno), tc.code, tc.errno, effect)
	}
	if checkBoth || tc.errno == syscall.EINVAL {
		cause := &os.PathError{Op: "truncate", Path: "file", Err: tc.errno}
		expectLocalFailure(t, truncateFailure("Truncate", gofs.Root(), cause, nil), tc.code, cause, effect)
		var closeErr error
		want := tc.code
		if cleanup {
			closeErr, want = os.ErrClosed, nil
		}
		err := truncateFailure("Open", gofs.Root(), cause, closeErr)
		expectLocalFailure(t, err, want, cause, effect)
		var failure *gofs.OpError
		if !errors.As(err, &failure) || failure.Op != "Open" || failure.Stage != "truncate" || cleanup && !errors.Is(err, closeErr) {
			t.Fatal(err)
		}
	}
}
