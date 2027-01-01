package fsarchive

import (
	"archive/zip"
	"compress/flate"
	"context"
	"hash/crc32"
	"io"
	"sync/atomic"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// A member slice keeps its private backing alive. The pool itself retains
// no image bytes, so a closed view cannot pin the archive.
type pool struct {
	domain string
	max    int64
	active atomic.Int64
}

type payload struct {
	data             []byte
	object           string
	size             int64
	crc              uint32
	stored, deflated bool
	verified         atomic.Bool
}

func fileError(op string, p gofs.Path, stage string, code, cause error) error {
	return &gofs.OpError{Op: op, Path: p, Stage: stage, Code: code, Err: cause, Effect: gofs.EffectNone}
}

func (m *payload) open(ctx context.Context, p gofs.Path, pool *pool) (gofs.File, error) {
	f := &file{path: p, member: m, pool: pool}
	if m.deflated {
		for {
			active := pool.active.Load()
			if active >= pool.max {
				return nil, fileError("Open", p, "decoders", ErrLimit, nil)
			}
			if pool.active.CompareAndSwap(active, active+1) {
				break
			}
		}
		f.stream = newDeflateStream(m)
		return f, nil
	}
	if m.stored {
		if err := m.verifyStore(ctx); err != nil {
			if err == zip.ErrChecksum {
				return nil, fileError("Open", p, "stored CRC", ErrFormat, err)
			}
			return nil, backend.ContextError(ctx, "Open", p, err)
		}
	}
	return &section{file: f}, nil
}

// verifyStore checks the complete immutable section, including empty
// members. Concurrent first opens may verify independently so cancellation
// of one caller never blocks a peer. Return the bare cause so each caller
// can identify the public operation that triggered verification.
func (m *payload) verifyStore(ctx context.Context) error {
	if m.verified.Load() {
		return nil
	}
	var crc uint32
	for data := m.data; len(data) != 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := min(chunk, len(data))
		crc = crc32.Update(crc, crc32.IEEETable, data[:n])
		data = data[n:]
	}
	if crc != m.crc {
		return zip.ErrChecksum
	}
	m.verified.Store(true)
	return nil
}

// Only sections expose ReadAt and Seek. The embedded file owns all
// lifetime state, including a decoder slot until terminal read or close.
type section struct{ *file }

type file struct {
	path     gofs.Path
	member   *payload
	pool     *pool
	offset   int64
	stream   *deflateStream
	terminal error
}

func (f *file) release() {
	if f.stream != nil {
		f.stream.decoder.Close()
		f.stream = nil
		f.pool.active.Add(-1)
	}
}

func (f *file) Close() error {
	if f.member == nil {
		return gofs.ErrClosed
	}
	f.release()
	*f = file{}
	return nil
}

func (f *file) Read(p []byte) (int, error) {
	if f.member == nil {
		return 0, gofs.ErrClosed
	}
	if f.terminal != nil {
		return 0, f.terminal
	}
	if len(p) == 0 {
		return 0, nil
	}
	if f.stream != nil {
		n, err := f.stream.read(p)
		if err != nil {
			if err != io.EOF {
				err = fileError("Read", f.path, "deflate", ErrFormat, err)
			}
			f.terminal = err
			f.release()
		}
		return n, err
	}
	n, err := readSection(f.member.data, p, f.offset)
	f.offset += int64(n)
	return n, err
}

func (s *section) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, gofs.ErrInvalidOptions
	}
	if s.member == nil {
		return 0, gofs.ErrClosed
	}
	return readSection(s.member.data, p, off)
}

func (s *section) Seek(delta int64, whence int) (int64, error) {
	if whence < io.SeekStart || whence > io.SeekEnd || whence == io.SeekStart && delta < 0 {
		return 0, gofs.ErrInvalidOptions
	}
	if s.member == nil {
		return 0, gofs.ErrClosed
	}
	var base int64
	switch whence {
	case io.SeekCurrent:
		base = s.offset
	case io.SeekEnd:
		base = s.member.size
	}
	pos, ok := position(base, delta)
	if !ok {
		return 0, gofs.ErrInvalidOptions
	}
	s.offset = pos
	return pos, nil
}

// Each open file owns one stream. During capture, metadata records can
// instead reuse a single stream after the previous record reached EOF.
type deflateStream struct {
	source  captureInput
	decoder io.ReadCloser
	left    int64
	crc     uint32
	want    uint32
	probe   [1]byte
}

func newDeflateStream(m *payload) *deflateStream {
	s := &deflateStream{left: m.size, want: m.crc}
	s.source.Reset(m.data)
	// A live file never retains or consults the acquisition context.
	s.decoder = flate.NewReader(&s.source.Reader)
	return s
}

func (s *deflateStream) resetForCapture(ctx context.Context, m *payload) error {
	s.left, s.crc, s.want = m.size, 0, m.crc
	s.source.ctx, s.source.left = ctx, chunk
	s.source.Reset(m.data)
	if s.decoder == nil {
		s.decoder = flate.NewReader(&s.source)
		return nil
	}
	return s.decoder.(flate.Resetter).Reset(&s.source, nil)
}

// flate reads exactly through the compressed stream when supplied a
// ByteReader. Probe one private byte at the declared end to detect excess
// output without exposing it or writing past the returned prefix.
func (s *deflateStream) read(p []byte) (int, error) {
	if s.left == 0 {
		p = s.probe[:]
	} else if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.decoder.Read(p)
	if int64(n) > s.left {
		return 0, zip.ErrFormat
	}
	s.left -= int64(n)
	s.crc = crc32.Update(s.crc, crc32.IEEETable, p[:n])
	if err == io.EOF {
		switch {
		case s.left != 0:
			err = io.ErrUnexpectedEOF
		case s.source.Len() != 0:
			err = zip.ErrFormat
		case s.crc != s.want:
			err = zip.ErrChecksum
		}
	}
	return n, err
}

func (f *file) Size(ctx context.Context) (int64, error) {
	if err := backend.CheckFile(ctx, "Size", f.path, f.member != nil, true); err != nil {
		return 0, err
	}
	if f.member.deflated {
		return 0, gofs.ErrNotSupported
	}
	return f.member.size, nil
}

func (f *file) Identity(ctx context.Context) (gofs.FileID, error) {
	if err := backend.CheckFile(ctx, "Identity", f.path, f.member != nil, true); err != nil {
		return gofs.FileID{}, err
	}
	return gofs.FileID{Domain: f.pool.domain, Object: f.member.object}, nil
}

func (f *file) Write([]byte) (int, error) {
	if f.member == nil {
		return 0, gofs.ErrClosed
	}
	return 0, gofs.ErrPermission
}

func (f *file) Truncate(ctx context.Context, size int64) error {
	if size < 0 {
		return gofs.ErrInvalidOptions
	}
	return backend.CheckFile(ctx, "Truncate", f.path, f.member != nil, false)
}

func (f *file) Sync(ctx context.Context) error {
	return backend.CheckFile(ctx, "Sync", f.path, f.member != nil, false)
}

func (f *file) TryLockExclusive(ctx context.Context) error {
	return backend.CheckFile(ctx, "TryLockExclusive", f.path, f.member != nil, false)
}
