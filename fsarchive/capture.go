package fsarchive

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

var (
	// ErrFormat indicates malformed framing, namespace or payload integrity.
	ErrFormat = errors.New("invalid archive")
	// ErrLimit indicates exhaustion of an archive budget.
	ErrLimit = errors.New("archive limit exceeded")
)

func failure(stage string, code, cause error) error {
	return &gofs.OpError{Op: "fsarchive.Open", Stage: stage, Code: code, Err: cause, Effect: gofs.EffectNone}
}

func malformed(stage string, cause error) error { return failure(stage, ErrFormat, cause) }
func limit(budget string) error                 { return failure(budget, ErrLimit, nil) }
func unsupported(feature string) error          { return failure(feature, gofs.ErrNotSupported, nil) }

// Keep even an empty or invalid spelling inside the operation boundary
// so callers extracting OpError for JSON logs retain the member name.
func memberError(name string, err error) error {
	if op, ok := err.(*gofs.OpError); ok {
		if op.Err == nil {
			op.Err = fmt.Errorf("member %q", name)
		} else {
			op.Err = fmt.Errorf("member %q: %w", name, op.Err)
		}
	}
	return err
}

func nilReader(r io.Reader) bool {
	switch v := reflect.ValueOf(r); v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}

func defaults(l Limits) Limits {
	set := func(p *int64, value int64) {
		if *p == 0 {
			*p = value
		}
	}
	set(&l.MaxInputBytes, 64<<20)
	set(&l.MaxSpoolBytes, 256<<20)
	set(&l.MaxRecords, 100000)
	set(&l.MaxNodes, 200000)
	set(&l.MaxNameBytes, 16<<20)
	set(&l.MaxMetadataBytes, 64<<20)
	set(&l.MaxDepth, 256)
	set(&l.MaxLinkBytes, 64<<10)
	set(&l.MaxMemberBytes, 256<<20)
	set(&l.MaxTotalBytes, 1<<30)
	set(&l.MaxDecoders, 64)
	return l
}

var captures atomic.Uint64

func capture(ctx context.Context, src io.Reader, format Format, limits Limits) (gofs.FS, error) {
	l := defaults(limits)
	maxBytes, budget := l.MaxInputBytes, "input"
	if format != TarGzip && l.MaxSpoolBytes < maxBytes {
		maxBytes, budget = l.MaxSpoolBytes, "spool"
	}
	data, err := collect(ctx, src, maxBytes, budget, false)
	if err != nil {
		return nil, err
	}
	if format == TarGzip {
		data, err = inflate(ctx, data, l.MaxSpoolBytes)
		if err != nil {
			return nil, err
		}
	}
	b := builder{ctx: ctx, format: format, limits: l, root: directory(), pool: &pool{max: l.MaxDecoders}}
	b.pool.domain = "fsarchive:" + strconv.FormatUint(captures.Add(1), 10)
	b.limits.MaxNodes-- // Root always exists.
	if format == ZIP {
		err = b.indexZIP(data)
	} else {
		err = b.indexTar(data)
		if err == nil {
			err = b.bindLinks()
		}
	}
	if err != nil {
		return nil, err
	}
	if err := b.check(); err != nil {
		return nil, err
	}
	return newView(b.root, b.pool), nil
}

const chunk = 32 << 10

// Only these concrete readers can write directly into the private image.
// Never ask an arbitrary reader for a size or use a length declared inside
// the archive.
func bufferedBytes(src io.Reader) int {
	switch r := src.(type) {
	case *bytes.Reader:
		return r.Len()
	case *bytes.Buffer:
		return r.Len()
	case *strings.Reader:
		return r.Len()
	}
	return -1
}

// Read at most one byte past the limit, even on a non-terminating source.
func collect(ctx context.Context, src io.Reader, maxBytes int64, budget string, compressed bool) ([]byte, error) {
	var data []byte
	left := min(maxBytes, int64(math.MaxInt))
	size := bufferedBytes(src)
	buffered := size >= 0 && int64(size) <= left
	request := captureRequest(chunk, left)
	if buffered {
		if err := ctx.Err(); err != nil {
			return nil, backend.ContextError(ctx, "fsarchive.Open", gofs.Path{}, err)
		}
		image, ok := fssupport.AllocateText(size)
		if !ok {
			return nil, limit(budget)
		}
		data = image[:0]
		request = 1 // Probe for EOF after filling the image.
	}
	scratch := make([]byte, request)
	for empty := 0; ; {
		buf := scratch
		direct := buffered && len(data) < size
		if direct {
			rest := data[len(data):size]
			buf = rest[:min(chunk, len(rest))]
		}
		buf = buf[:captureRequest(len(buf), left)]
		n, eof, err := readChunk(ctx, src, buf, compressed)
		if err != nil {
			return nil, err
		}
		if int64(n) > left {
			return nil, limit(budget)
		}
		start := len(data)
		if n > cap(data)-start {
			// Double on growth. start+left never exceeds the
			// addressable budget, even on a 32-bit host.
			growth := min(int(left), max(n, start))
			next, ok := fssupport.AllocateText(start + growth)
			if !ok {
				return nil, limit(budget)
			}
			copy(next, data)
			data = next
		}
		data = data[:start+n]
		if !direct {
			copy(data[start:], buf[:n])
		}
		left -= int64(n)
		if eof {
			return data, nil
		}
		if n == 0 {
			empty++
			if empty >= 100 {
				return nil, failure("source", nil, io.ErrNoProgress)
			}
		} else {
			empty = 0
		}
	}
}

// Keep source failures behind a nil-code operation boundary. A blocked
// read can wake on cancellation, even at EOF or on the one-byte probe.
// Retain any independent read error alongside the cancellation cause.
func readChunk(ctx context.Context, src io.Reader, buf []byte, compressed bool) (int, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, backend.ContextError(ctx, "fsarchive.Open", gofs.Path{}, err)
	}
	n, err := src.Read(buf)
	if canceled := ctx.Err(); canceled != nil {
		if err != nil && err != io.EOF && !fssupport.SameError(err, canceled) {
			canceled = errors.Join(err, canceled)
		}
		return 0, false, backend.ContextError(ctx, "fsarchive.Open", gofs.Path{}, canceled)
	}
	if err != nil && err != io.EOF {
		if compressed {
			return 0, false, malformed("gzip", err)
		}
		return 0, false, failure("source", nil, err)
	}
	if n < 0 || n > len(buf) {
		return 0, false, failure("source", nil, fmt.Errorf("invalid read count %d", n))
	}
	return n, err == io.EOF, nil
}

// A decoder may consume many empty blocks in a single Read. Check the
// context on compressed input as well as output. Implement io.ByteReader
// so the decoder stops at the exact end of the compressed stream.
type captureInput struct {
	bytes.Reader
	ctx  context.Context
	left int
}

func (r *captureInput) Read(p []byte) (int, error) {
	if r.left == 0 {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		r.left = chunk
	}
	n, err := r.Reader.Read(p[:min(len(p), r.left)])
	r.left -= n
	return n, err
}

func (r *captureInput) ReadByte() (byte, error) {
	if r.left == 0 {
		var buf [1]byte
		_, err := r.Read(buf[:])
		return buf[0], err
	}
	r.left--
	return r.Reader.ReadByte()
}

func inflate(ctx context.Context, data []byte, maxBytes int64) ([]byte, error) {
	r := &captureInput{ctx: ctx, left: chunk}
	r.Reset(data)
	var z gzip.Reader
	readHeader := func(stage string) error {
		remaining := data[len(data)-r.Len():]
		// compress/gzip ignores the three reserved FLG bits.
		if len(remaining) >= 10 && remaining[3]&0xe0 != 0 {
			return malformed(stage, gzip.ErrHeader)
		}
		if err := z.Reset(r); err != nil {
			if canceled := ctx.Err(); canceled != nil {
				return backend.ContextError(ctx, "fsarchive.Open", gofs.Path{}, canceled)
			}
			return malformed(stage, unexpected(err))
		}
		return nil
	}
	if err := readHeader("gzip header"); err != nil {
		return nil, err
	}
	z.Multistream(false)
	defer z.Close()
	out, err := collect(ctx, &z, maxBytes, "spool", true)
	if err != nil {
		return nil, err
	}
	if r.Len() != 0 {
		// Distinguish trailing garbage from a recognizable second
		// member without inflating any of its payload.
		suffix := data[len(data)-r.Len():]
		if suffix[0] != 0x1f || len(suffix) > 1 && suffix[1] != 0x8b {
			return nil, malformed("gzip suffix", gzip.ErrHeader)
		}
		if err := readHeader("gzip suffix"); err != nil {
			return nil, err
		}
		return nil, unsupported("multiple gzip members")
	}
	return out, nil
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}
