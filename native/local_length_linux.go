package native

import (
	"context"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures (unfolding f.fileState(read, write) in f.file) == old(unfolding f.fileState(read, write) in f.file)
// @ ensures (unfolding f.fileState(read, write) in f.path.value) == old(unfolding f.fileState(read, write) in f.path.value)
// @ ensures 0 <= size && (err != nil ==> size == 0)
// @ ensures err == nil ==> ctx != nil && (read || write)
func (f *localFile) Size(ctx context.Context /*@ , ghost read bool, ghost write bool @*/) (size int64, err error) {
	// @ unfold f.fileState(read, write)
	fd, p := f.file, f.path
	// @ fold f.fileState(read, write)
	if err := backend.CheckFile(ctx, "Size", p, fd != nil, true); err != nil {
		return 0, err
	}
	if err := linuxSizeSupport(fd); err != nil {
		return 0, linuxFailure("Size", p, "filesystem", err, gofs.EffectNone)
	}
	info, err := statLocalOnThread(fd, "", &localIDs{})
	if err != nil {
		return 0, linuxFailure("Size", p, "stat", err, gofs.EffectNone)
	}
	if !info.SizeKnown || info.Size < 0 {
		return 0, gofs.ErrNotSupported
	}
	return info.Size, nil
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures (unfolding f.fileState(read, write) in f.file) == old(unfolding f.fileState(read, write) in f.file)
// @ ensures (unfolding f.fileState(read, write) in f.path.value) == old(unfolding f.fileState(read, write) in f.path.value)
// @ ensures err == nil ==> ctx != nil && size >= 0 && write
func (f *localFile) Truncate(ctx context.Context, size int64 /*@ , ghost read bool, ghost write bool @*/) (err error) {
	// @ unfold f.fileState(read, write)
	fd, p, writable := f.file, f.path, f.write
	// @ fold f.fileState(read, write)
	if size < 0 {
		return gofs.ErrInvalidOptions
	}
	if err := backend.CheckFile(ctx, "Truncate", p, fd != nil, writable); err != nil {
		return err
	}
	if err := fd.Truncate(size); err != nil {
		return truncateFailure(p, err)
	}
	return nil
}

// os.File wraps a syscall failure. Only a definite refusal makes a fallback
// safe. In particular, EINVAL can also mean an unsupported length.
//
// @ requires cause != nil
// @ ensures err != nil
func truncateFailure(p gofs.Path, cause error) (err error) {
	switch fssupport.SingleCause[*gofs.OpError](cause) {
	case syscall.ENOSYS, syscall.EOPNOTSUPP:
		return &gofs.OpError{Op: "Truncate", Path: p, Stage: "truncate", Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: cause}
	}
	return linuxFailure("Truncate", p, "truncate", cause, linuxMutationEffect(cause, 0))
}
