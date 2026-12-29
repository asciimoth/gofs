package native

import (
	"context"
	"io"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

type winFile struct {
	h                       windows.Handle
	path                    gofs.Path
	read, write, appendMode bool
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(false, false)
func (f *winFile) Close( /*@ ghost read bool, ghost write bool @*/ ) (err error) {
	// @ unfold f.fileState(read, write)
	h, path, writable := f.h, f.path, f.write
	*f = winFile{}
	// @ fold f.fileState(false, false)
	if h == 0 {
		return gofs.ErrClosed
	}
	if err := windows.CloseHandle(h); err != nil {
		// A provider can report a delayed write failure at close.
		effect := gofs.EffectNone
		if writable {
			effect = gofs.EffectUnknown
		}
		return &gofs.OpError{Op: "Close", Path: path, Stage: "CloseHandle", Effect: effect, Err: err}
	}
	return nil
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures 0 <= size && (err != nil ==> size == 0)
// @ ensures err == nil ==> ctx != nil && (read || write)
func (f *winFile) Size(ctx context.Context /*@ , ghost read bool, ghost write bool @*/) (size int64, err error) {
	// @ unfold f.fileState(read, write)
	h, path := f.h, f.path
	// @ fold f.fileState(read, write)
	if err := backend.CheckFile(ctx, "Size", path, h != 0, true); err != nil {
		return 0, err
	}
	size, err = winLength(h)
	if err != nil {
		return 0, winFailure("Size", path, err, false)
	}
	if size < 0 {
		return 0, gofs.ErrNotSupported
	}
	return size, nil
}

// @ requires f.fileState(read, write)
// @ ensures f.fileState(read, write)
// @ ensures err == nil ==> ctx != nil && size >= 0 && write
func (f *winFile) Truncate(ctx context.Context, size int64 /*@ , ghost read bool, ghost write bool @*/) (err error) {
	// @ unfold f.fileState(read, write)
	h, path, writable := f.h, f.path, f.write
	// @ fold f.fileState(read, write)
	if size < 0 {
		return gofs.ErrInvalidOptions
	}
	if err := backend.CheckFile(ctx, "Truncate", path, h != 0, writable); err != nil {
		return err
	}
	return winFailure("Truncate", path, winResize(h, size), true)
}

// Keep every native request within both a DWORD and a signed Go int.
const winMaxTransfer = 1 << 30

// @ requires remaining > 0
// @ ensures 0 < count && count <= remaining && count <= winMaxTransfer
// @ ensures count == remaining || count == winMaxTransfer
func winChunk(remaining int) (count int) {
	if remaining > winMaxTransfer {
		return winMaxTransfer
	}
	return remaining
}

// @ requires f.fileState(read, write) && buffer(p)
// @ ensures f.fileState(read, write) && buffer(p)
// @ ensures 0 <= n && n <= len(p)
// @ ensures !read ==> n == 0 && err != nil
// @ ensures !read ==> (unfolding buffer(p) in forall i int :: 0 <= i && i < len(p) ==> p[i] == old(unfolding buffer(p) in p[i]))
func (f *winFile) Read(p []byte /*@ , ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)
	h, path, readable := f.h, f.path, f.read
	// @ fold f.fileState(read, write)
	if h == 0 {
		return 0, gofs.ErrClosed
	}
	if !readable {
		return 0, gofs.ErrPermission
	}
	if len(p) == 0 {
		return 0, nil
	}
	count := winChunk(len(p))
	// @ unfold buffer(p)
	got, err := winRead(h, p[:count])
	// @ fold buffer(p)
	if got > uint64(count) {
		return 0, &gofs.OpError{Op: "Read", Path: path, Stage: "invalid read count", Effect: gofs.EffectNone, Err: err}
	}
	if got == 0 && err == nil {
		return 0, io.EOF
	}
	return int(got), winFailure("Read", path, err, false)
}

// @ requires f.fileState(read, write) && 0 < q && q <= 1
// @ requires forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures f.fileState(read, write)
// @ ensures forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
// @ ensures forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
// @ ensures 0 <= n && n <= len(p) && (n < len(p) ==> err != nil)
// @ ensures !write ==> n == 0 && err != nil
func (f *winFile) Write(p []byte /*@ , ghost q perm, ghost read bool, ghost write bool @*/) (n int, err error) {
	// @ unfold f.fileState(read, write)
	h, path, writable, appendMode := f.h, f.path, f.write, f.appendMode
	// @ fold f.fileState(read, write)
	if h == 0 {
		return 0, gofs.ErrClosed
	}
	if !writable {
		return 0, gofs.ErrPermission
	}
	// @ winSliceLength(p)
	// @ invariant 0 <= n && n <= len(p)
	// @ invariant forall i int :: { &p[i] } 0 <= i && i < len(p) ==> acc(&p[i], q)
	// @ invariant forall i int :: 0 <= i && i < len(p) ==> p[i] == old(p[i])
	// @ decreases len(p)-n
	for n < len(p) {
		count := winChunk(len(p) - n)
		chunk := p[n : n+count]
		// @ assert forall i int :: { &chunk[i] } 0 <= i && i < len(chunk) ==> &chunk[i] == &p[n+i]
		// @ assert forall i int :: { &chunk[i] } 0 <= i && i < len(chunk) ==> acc(&chunk[i], q)
		written, err := winWrite(h, chunk, appendMode /*@ , q/2 @*/)
		if written > uint64(count) {
			return n, &gofs.OpError{Op: "Write", Path: path, Stage: "invalid write count", Effect: gofs.EffectUnknown, Err: err}
		}
		n += int(written)
		if err != nil {
			return n, winWriteFailure(path, err, n)
		}
		if int(written) != count {
			return n, &gofs.OpError{Op: "Write", Path: path, Stage: "short write", Effect: gofs.EffectUnknown, Err: io.ErrShortWrite}
		}
	}
	return n, nil
}
