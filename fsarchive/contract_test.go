package fsarchive_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

type fileExtensions interface {
	Identity(context.Context) (gofs.FileID, error)
	TryLockExclusive(context.Context) error
	Sync(context.Context) error
}
type viewExtensions interface {
	CheckDirSync(context.Context) error
	SyncDir(context.Context) error
	WriteAtomic(context.Context, gofs.Path, io.Reader, gofs.CreateSecurity) error
	RenameAtomic(context.Context, gofs.Path, gofs.Path, gofs.RenameOptions) error
}

func id(t testing.TB, f gofs.File) gofs.FileID {
	t.Helper()
	id, err := f.(fileExtensions).Identity(ctx)
	check(t, err)
	if id.Domain == "" || id.Object == "" {
		t.Fatal(id)
	}
	return id
}

func TestHardLinks(t *testing.T) {
	for _, p := range profiles[:2] {
		data := image(t, p, alias("sub/forward", "./back"), regular("original", "bytes"), alias("back", "original"))
		// Count both aliases and the implicit parent, but charge the
		// shared payload once. Link targets have a separate limit.
		limits := fsarchive.Limits{
			MaxNodes:      5,
			MaxNameBytes:  int64(len("sub/forward") + len("original") + len("back")),
			MaxLinkBytes:  int64(len("original")),
			MaxTotalBytes: int64(len("bytes")),
		}
		for _, short := range []fsarchive.Limits{
			{MaxNodes: limits.MaxNodes - 1},
			{MaxNameBytes: limits.MaxNameBytes - 1},
			{MaxLinkBytes: limits.MaxLinkBytes - 1},
			{MaxTotalBytes: limits.MaxTotalBytes - 1},
		} {
			rejected(t, p.format, data, short, fsarchive.ErrLimit)
		}
		v := open(t, p.format, data, limits)
		other := open(t, p.format, data, fsarchive.Limits{})
		original := file(t, v, "/original")
		second := file(t, other, "/original")
		check(t, other.Close())
		if id(t, original).Domain == id(t, second).Domain {
			t.Fatal("capture domain reused")
		}
		contents(t, second, "bytes")
		info, err := v.Lstat(ctx, gofs.MustPath("/original"))
		check(t, err)
		sub, err := v.Sub(ctx, gofs.MustPath("/sub"))
		check(t, err)
		check(t, v.Close())
		got, err := sub.Lstat(ctx, gofs.MustPath("/forward"))
		check(t, err)
		f := file(t, sub, "/forward")
		if info != got || id(t, original) != id(t, f) {
			t.Fatal(info, got)
		}
		check(t, sub.Close())
		contents(t, original, "bytes")
		contents(t, f, "bytes")
	}
}

func TestHardLinkFailure(t *testing.T) {
	for _, p := range profiles[:2] {
		data := image(t, p, alias("first", "second"), alias("./second", "./missing"))
		err := rejected(t, p.format, data, fsarchive.Limits{}, fsarchive.ErrFormat)
		if !errors.Is(err, tar.ErrHeader) || errors.Is(err, gofs.ErrNotExist) ||
			!strings.Contains(err.Error(), `"./second"`) || !strings.Contains(err.Error(), `"./missing"`) {
			t.Fatal(err)
		}
	}
}

func TestMemberDiagnostics(t *testing.T) {
	// The member is not necessarily a valid virtual path. Its quoted
	// spelling must survive extracting the operation for structured logs.
	const name = "bad\nname"
	for _, p := range profiles {
		data := image(t, p, regular(name, "data"))
		for stage, limits := range map[string]fsarchive.Limits{
			"member bytes": {MaxMemberBytes: 3},
			"names":        {MaxNameBytes: 3},
		} {
			err := rejected(t, p.format, data, limits, fsarchive.ErrLimit)
			var op *gofs.OpError
			if !errors.As(err, &op) || op.Stage != stage {
				t.Fatal(err)
			}
			raw, err := json.Marshal(op)
			check(t, err)
			var record struct{ Err string }
			check(t, json.Unmarshal(raw, &record))
			if !strings.Contains(record.Err, `"bad\nname"`) {
				t.Fatalf("%s lost member in %s", p.suffix, raw)
			}
		}
	}
}

func TestMalformedMemberDiagnostics(t *testing.T) {
	// An empty spelling is different from a missing member header.
	for _, p := range profiles {
		data := image(t, p, regular("", ""))
		err := rejected(t, p.format, data, fsarchive.Limits{}, fsarchive.ErrFormat)
		if !strings.Contains(err.Error(), `member ""`) || !errors.Is(err, gofs.ErrInvalidPath) {
			t.Errorf("%s lost empty name: %v", p.suffix, err)
		}
	}
	// The central name is complete, even though the extra field is not.
	d := stored("broken", nil, nil)
	le.PutUint16(d[central(d)+30:], 1)
	err := rejected(t, fsarchive.ZIP, d, fsarchive.Limits{}, fsarchive.ErrFormat)
	if !strings.Contains(err.Error(), `member "broken"`) || !errors.Is(err, zip.ErrFormat) {
		t.Fatal(err)
	}
}

func exerciseRights(t testing.TB, v gofs.FS, name string) {
	t.Helper()
	p := gofs.MustPath(name)
	ext := v.(viewExtensions)
	src := strings.NewReader("secret")
	want(t, ext.CheckDirSync(ctx), gofs.ErrPermission)
	want(t, ext.SyncDir(ctx), gofs.ErrPermission)
	want(t, ext.WriteAtomic(ctx, p, nil, gofs.CreateSecurity{}), gofs.ErrInvalidOptions)
	want(t, ext.WriteAtomic(ctx, p, src, gofs.CreateSecurity{}), gofs.ErrPermission)
	want(t, ext.RenameAtomic(ctx, p, p, gofs.RenameOptions{}), gofs.ErrPermission)
	if src.Len() != 6 {
		t.Fatal("read caller source")
	}
	want(t, v.Mkdir(ctx, p, gofs.CreateSecurity{Access: 9}), gofs.ErrInvalidOptions)
	want(t, v.Remove(ctx, p), gofs.ErrPermission)
	want(t, v.Rename(ctx, p, gofs.Path{}, gofs.RenameOptions{}), gofs.ErrInvalidPath)
	want(t, v.CreateSymlink(ctx, p, gofs.LinkTarget{}, gofs.SymlinkOptions{}), gofs.ErrPermission)
	want(t, v.Chmod(ctx, p, 0), gofs.ErrPermission)
	want(t, v.Chown(ctx, p, gofs.OptionalPrincipal{}, gofs.OptionalPrincipal{}), gofs.ErrInvalidOptions)
	want(t, v.SetModTime(ctx, p, time.Time{}), gofs.ErrPermission)
	for _, test := range []struct {
		o    gofs.OpenOptions
		code error
	}{
		{gofs.OpenOptions{Append: true}, gofs.ErrInvalidOptions},
		{gofs.OpenOptions{Read: true, Create: true}, gofs.ErrPermission},
		{gofs.OpenOptions{Write: true}, gofs.ErrPermission},
	} {
		f, err := v.Open(ctx, gofs.MustPath("/missing/child"), test.o)
		if f != nil {
			t.Fatal(f)
		}
		want(t, err, test.code)
	}
}

func exerciseFile(t testing.TB, f gofs.File, deflated bool) {
	t.Helper()
	ops := f.(fileExtensions)
	want(t, ops.Sync(ctx), gofs.ErrPermission)
	want(t, ops.TryLockExclusive(ctx), gofs.ErrPermission)
	want(t, f.Truncate(ctx, -1), gofs.ErrInvalidOptions)
	want(t, f.Truncate(ctx, 0), gofs.ErrPermission)
	n, err := f.Write(nil)
	if n != 0 {
		t.Fatal(n)
	}
	want(t, err, gofs.ErrPermission)
	if _, ok := f.(io.WriterAt); ok {
		t.Fatal("WriterAt exposed")
	}
	_, err = f.Read(nil)
	check(t, err)
	r, random := f.(io.ReaderAt)
	s, seek := f.(io.Seeker)
	if random == deflated || seek == deflated {
		t.Fatal(random, seek)
	}
	size, err := f.Size(ctx)
	if deflated {
		want(t, err, gofs.ErrNotSupported)
	} else {
		check(t, err)
		n, err := r.ReadAt(nil, -1)
		want(t, err, gofs.ErrInvalidOptions)
		if n != 0 {
			t.Fatal("negative offset returned bytes", n)
		}
		_, err = s.Seek(0, 77)
		want(t, err, gofs.ErrInvalidOptions)
		_, err = s.Seek(-1, io.SeekStart)
		want(t, err, gofs.ErrInvalidOptions)
		_, err = s.Seek(-size-1, io.SeekEnd)
		want(t, err, gofs.ErrInvalidOptions)
		pos, err := s.Seek(-size, io.SeekEnd)
		check(t, err)
		if pos != 0 {
			t.Fatal("seek back from end", pos)
		}
		_, err = s.Seek(size, io.SeekCurrent)
		check(t, err)
		_, err = s.Seek(0, io.SeekStart)
		check(t, err)
		if size > 0 {
			n, err := r.ReadAt(make([]byte, 2), size-1)
			if n != 1 || err != io.EOF {
				t.Fatal(n, err)
			}
		}
	}
}

func TestRightsAndDecoderLifetime(t *testing.T) {
	for _, p := range profiles {
		data := image(t, p, regular("dir/f", strings.Repeat("x", 80000)))
		v := open(t, p.format, data, fsarchive.Limits{MaxDecoders: 1})
		sub, err := v.Sub(ctx, gofs.MustPath("/dir"))
		check(t, err)
		exerciseRights(t, sub, "/f")
		f := file(t, v, "/dir/f")
		exerciseFile(t, f, p.method == zip.Deflate)
		if p.method == zip.Deflate {
			peer, err := sub.Open(ctx, gofs.MustPath("/f"), gofs.OpenOptions{})
			if peer != nil {
				t.Fatal(peer)
			}
			want(t, err, fsarchive.ErrLimit)
		}
		_, err = f.Read(make([]byte, 1))
		check(t, err)
		check(t, f.Close())
		_, err = f.(fileExtensions).Identity(ctx)
		want(t, err, gofs.ErrClosed)
		f = file(t, sub, "/f")
		n, err := io.Copy(io.Discard, f)
		check(t, err)
		if n != 80000 {
			t.Fatal(n)
		}
		contents(t, file(t, v, "/dir/f"), strings.Repeat("x", 80000))
		check(t, f.Close())
		check(t, sub.Close())
		check(t, v.Close())
		want(t, v.(viewExtensions).SyncDir(ctx), gofs.ErrClosed)
	}
}

func TestArchiveDenialPrecedence(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			v := open(t, p.format, image(t, p, regular("file", "original")), fsarchive.Limits{})
			ext := v.(viewExtensions)
			f := file(t, v, "/file")
			ops := f.(fileExtensions)
			src := readerFunc(func([]byte) (int, error) {
				t.Fatal("denied write consumed input")
				return 0, io.EOF
			})
			root := gofs.Root()
			bad := gofs.CreateSecurity{Access: 9}
			denied := func(code error) {
				t.Helper()
				// Validate before closure, then deny before root or lookup rules.
				want(t, ext.WriteAtomic(ctx, root, src, bad), gofs.ErrInvalidOptions)
				want(t, ext.WriteAtomic(ctx, root, (*bytes.Reader)(nil), gofs.CreateSecurity{}), gofs.ErrInvalidOptions)
				want(t, ext.RenameAtomic(ctx, root, gofs.Path{}, gofs.RenameOptions{}), gofs.ErrInvalidPath)
				want(t, v.CreateSymlink(ctx, root, gofs.LinkTarget{}, gofs.SymlinkOptions{Security: bad}), gofs.ErrInvalidOptions)
				want(t, ext.WriteAtomic(ctx, root, src, gofs.CreateSecurity{}), code)
				want(t, ext.RenameAtomic(ctx, root, root, gofs.RenameOptions{}), code)
				want(t, ext.CheckDirSync(ctx), code)
				want(t, ext.SyncDir(ctx), code)
				want(t, ops.Sync(ctx), code)
				want(t, ops.TryLockExclusive(ctx), code)
			}
			denied(gofs.ErrPermission)
			check(t, v.Close())
			contents(t, f, "original")
			denied(gofs.ErrClosed)
		})
	}
}

type readerFunc func([]byte) (int, error)

func (r readerFunc) Read(p []byte) (int, error) { return r(p) }

func TestInvalidOptionsBeforeRead(t *testing.T) {
	src := readerFunc(func([]byte) (int, error) {
		t.Fatal("invalid options consumed input")
		return 0, io.EOF
	})
	invalid := func(c context.Context, r io.Reader, format fsarchive.Format, limits fsarchive.Limits) {
		t.Helper()
		root, err := fsarchive.Open(c, r, format, limits)
		if root != nil {
			t.Fatal("published view for invalid options")
		}
		want(t, err, gofs.ErrInvalidOptions)
	}
	for _, c := range []context.Context{nil, (*countdown)(nil)} {
		invalid(c, src, fsarchive.Tar, fsarchive.Limits{})
	}
	for _, src := range []io.Reader{nil, (*bytes.Reader)(nil), readerFunc(nil)} {
		invalid(ctx, src, fsarchive.Tar, fsarchive.Limits{})
	}
	for _, format := range []fsarchive.Format{0, fsarchive.ZIP + 1} {
		invalid(ctx, src, format, fsarchive.Limits{})
	}
	for _, limits := range []fsarchive.Limits{
		{MaxInputBytes: -1}, {MaxSpoolBytes: -1}, {MaxRecords: -1},
		{MaxNodes: -1}, {MaxNameBytes: -1}, {MaxMetadataBytes: -1},
		{MaxDepth: -1}, {MaxLinkBytes: -1}, {MaxMemberBytes: -1},
		{MaxTotalBytes: -1}, {MaxDecoders: -1},
	} {
		invalid(ctx, src, fsarchive.Tar, limits)
	}
}

func TestSourceBoundary(t *testing.T) {
	src := struct{ io.Reader }{bytes.NewReader(make([]byte, 1024))}
	root, err := fsarchive.Open(ctx, src, fsarchive.Tar, fsarchive.Limits{})
	check(t, err)
	check(t, root.Close())
	for _, cause := range []error{fsarchive.ErrLimit, fsarchive.ErrFormat, gofs.ErrNotExist, io.ErrUnexpectedEOF} {
		for _, count := range []int{-1, 1, 1 << 30} {
			r := readerFunc(func([]byte) (int, error) { return count, cause })
			v, err := fsarchive.Open(ctx, r, fsarchive.Tar, fsarchive.Limits{})
			want(t, err, nil)
			var op *gofs.OpError
			if v != nil || !errors.Is(err, cause) || !errors.As(err, &op) || op.Op != "fsarchive.Open" || op.Stage != "source" {
				t.Fatal(v, err)
			}
		}
	}
	for _, n := range []int{-1, 0, 1 << 30} {
		_, err := fsarchive.Open(ctx, readerFunc(func([]byte) (int, error) { return n, nil }), fsarchive.Tar, fsarchive.Limits{})
		want(t, err, nil)
	}
}

func TestCanceledBeforeCapture(t *testing.T) {
	c, cancel := context.WithCancelCause(ctx)
	cancel(io.ErrClosedPipe)
	blocked := readerFunc(func([]byte) (int, error) {
		t.Fatal("started a source read after cancellation")
		return 0, io.EOF
	})
	for _, src := range []io.Reader{blocked, bytes.NewReader(make([]byte, 1024))} {
		v, err := fsarchive.Open(c, src, fsarchive.Tar, fsarchive.Limits{})
		want(t, err, nil)
		var op *gofs.OpError
		if v != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, io.ErrClosedPipe) ||
			!errors.As(err, &op) || op.Op != "fsarchive.Open" || op.Stage != "context" {
			t.Fatal(v, err)
		}
	}
}

func TestCancellationAtSourceEOF(t *testing.T) {
	for _, format := range []fsarchive.Format{fsarchive.Tar, fsarchive.TarGzip, fsarchive.ZIP} {
		c, cancel := context.WithCancelCause(ctx)
		// The caller canceled while Read was blocked. Check the context
		// before trying to parse even a short or malformed final chunk.
		src := readerFunc(func(buf []byte) (int, error) {
			cancel(gofs.ErrNotExist)
			return copy(buf, "short"), io.EOF
		})
		v, err := fsarchive.Open(c, src, format, fsarchive.Limits{})
		want(t, err, nil)
		if v != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrNotExist) || errors.Is(err, io.EOF) {
			t.Fatal(v, err)
		}
	}
}

func TestCancellationDuringLimitProbe(t *testing.T) {
	for _, readErr := range []error{nil, io.EOF} {
		c, cancel := context.WithCancelCause(ctx)
		src := readerFunc(func(p []byte) (int, error) {
			cancel(io.ErrClosedPipe)
			return copy(p, "ab"), readErr
		})
		v, err := fsarchive.Open(c, src, fsarchive.Tar, fsarchive.Limits{MaxInputBytes: 1})
		want(t, err, nil)
		if v != nil || !errors.Is(err, context.Canceled) || !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(v, err)
		}
	}
}

func TestCancellationDuringSourceFailure(t *testing.T) {
	for _, readErr := range []error{context.Canceled, io.ErrClosedPipe} {
		c, cancel := context.WithCancelCause(ctx)
		src := readerFunc(func(p []byte) (int, error) {
			cancel(gofs.ErrPermission)
			return copy(p, "partial"), readErr
		})
		v, err := fsarchive.Open(c, src, fsarchive.Tar, fsarchive.Limits{})
		want(t, err, nil)
		if v != nil || !errors.Is(err, readErr) || !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrPermission) {
			t.Fatal(v, err)
		}
	}
}

func TestSourceProgress(t *testing.T) {
	for _, stalls := range []int{99, 100} {
		calls := 0
		src := readerFunc(func(p []byte) (int, error) {
			calls++
			if calls%(stalls+1) != 0 {
				return 0, nil
			}
			// Supply one empty tar end block at a time. Progress must
			// reset the stall count, and EOF may accompany the last block.
			clear(p[:512])
			if calls == 2*(stalls+1) {
				return 512, io.EOF
			}
			return 512, nil
		})
		v, err := fsarchive.Open(ctx, src, fsarchive.Tar, fsarchive.Limits{MaxInputBytes: 1024})
		if stalls == 100 {
			want(t, err, nil)
			if calls != 100 || v != nil || !errors.Is(err, io.ErrNoProgress) {
				t.Fatal(calls, v, err)
			}
			continue
		}
		check(t, err)
		check(t, v.Close())
	}
}

type countdown struct {
	context.Context
	cancel context.CancelCauseFunc
	left   int
}

func (c *countdown) Err() error {
	c.left--
	if c.left == 0 {
		c.cancel(gofs.ErrNotExist)
	}
	return c.Context.Err()
}

func interrupt(t testing.TB, step int, call func(context.Context) error) bool {
	t.Helper()
	c, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	err := call(&countdown{c, cancel, step})
	if err == nil {
		return false
	}
	want(t, err, nil)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrNotExist) {
		t.Fatal(err)
	}
	return true
}

func TestCaptureCancellation(t *testing.T) {
	for _, p := range profiles {
		// Span multiple chunks during both Store verification and Deflate
		// decoding, after a preceding link has used the metadata decoder.
		r := []record{
			regular("f", strings.Repeat("a", 80000)),
			link("first", "f"), link("s", strings.Repeat("target", 7000)),
		}
		if p.format != fsarchive.ZIP {
			r = append(r, alias("h", "f"))
		}
		data := image(t, p, r...)
		switch p.format {
		case fsarchive.Tar:
			data = append(data, make([]byte, 512)...)
		case fsarchive.TarGzip:
			// Cross a chunk boundary in the gzip header itself. A
			// canceled header read must preserve the context cause.
			extra := make([]byte, 2+32768)
			le.PutUint16(extra, uint16(len(extra)-2))
			data[3] |= 4 // FEXTRA
			data = append(append(data[:10:10], extra...), data[10:]...)
		}
		for i := 1; interrupt(t, i, func(c context.Context) error {
			v, err := fsarchive.Open(c, bytes.NewReader(data), p.format, fsarchive.Limits{})
			if v != nil {
				check(t, v.Close())
				if err != nil {
					t.Fatalf("%s published a partial image on cancellation: %v", p.suffix, err)
				}
			}
			return err
		}); i++ {
		}
		v := open(t, p.format, data, fsarchive.Limits{})
		if !interrupt(t, 2, func(c context.Context) error {
			d, err := v.OpenDir(c, gofs.Root())
			if d != nil {
				check(t, d.Close())
			}
			return err
		}) {
			t.Fatal("missed directory snapshot interruption")
		}
		if p.format == fsarchive.ZIP && p.method == zip.Store {
			if !interrupt(t, 3, func(c context.Context) error {
				_, err := v.Open(c, gofs.MustPath("/f"), gofs.OpenOptions{})
				return err
			}) {
				t.Fatal("missed checksum interruption")
			}
		}
		contents(t, file(t, v, "/f"), r[0].body)
		if p.format == fsarchive.ZIP && p.method == zip.Store {
			// The first successful open cached the checksum. Repeating
			// the same request now skips the checksum cancellation point.
			if interrupt(t, 3, func(c context.Context) error {
				f, err := v.Open(c, gofs.MustPath("/f"), gofs.OpenOptions{})
				if err != nil {
					return err
				}
				return f.Close()
			}) {
				t.Fatal("repeated checksum after verified open")
			}
		}
		check(t, v.Close())
	}
}

func TestCancellationInsideDeflate(t *testing.T) {
	// Non-final empty blocks can consume many chunks of compressed input
	// without giving the caller a single byte of output.
	blocks := bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, 65536)
	z := compress(t, make([]byte, 1024))
	z = append(append(z[:10:10], blocks...), z[10:]...)
	d := image(t, profiles[3], link("link", "target"))
	start := 30 + int(le.Uint16(d[26:])) + int(le.Uint16(d[28:]))
	c := central(d)
	for _, off := range []int{c - 8, c + 20, len(d) - 6} {
		le.PutUint32(d[off:], le.Uint32(d[off:])+uint32(len(blocks)))
	}
	d = append(append(d[:start:start], blocks...), d[start:]...)
	for format, data := range map[fsarchive.Format][]byte{fsarchive.TarGzip: z, fsarchive.ZIP: d} {
		v := open(t, format, data, fsarchive.Limits{})
		check(t, v.Close())

		// Start counting only after the source has handed off the image.
		c, cancel := context.WithCancelCause(ctx)
		probe := &countdown{Context: c, cancel: cancel}
		src := readerFunc(func(p []byte) (int, error) {
			n := copy(p, data)
			data = data[n:]
			if len(data) == 0 {
				probe.left = 8
				return n, io.EOF
			}
			return n, nil
		})
		v, err := fsarchive.Open(probe, src, format, fsarchive.Limits{})
		cancel(nil)
		if v != nil {
			check(t, v.Close())
			t.Errorf("format %d finished without checking cancellation during decompression", format)
			continue
		}
		want(t, err, nil)
		if !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

func TestCloseRace(t *testing.T) {
	v := open(t, fsarchive.ZIP, image(t, profiles[3], regular("x", "data")), fsarchive.Limits{})
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := v.Open(ctx, gofs.MustPath("/x"), gofs.OpenOptions{})
			if err == nil {
				data, err := io.ReadAll(f)
				if err != nil || string(data) != "data" || f.Close() != nil {
					t.Error(data, err)
				}
			} else if !errors.Is(err, gofs.ErrClosed) {
				t.Error(err)
			}
		}()
	}
	check(t, v.Close())
	wg.Wait()
}

func TestIndependentDirectorySnapshots(t *testing.T) {
	for _, count := range []int{16, 17, 256} {
		records := directoryRecords(count)
		for i := range records {
			records[i].body = strings.Repeat("x", i) // Distinguish metadata after sorting.
		}
		v := open(t, fsarchive.ZIP, image(t, profiles[2], records...), fsarchive.Limits{})
		peer, err := v.Sub(ctx, gofs.Root())
		check(t, err)
		expected := make([]gofs.Entry, count)
		for i, r := range records {
			info, err := v.Lstat(ctx, gofs.MustPath("/"+r.name))
			check(t, err)
			expected[i] = gofs.Entry{Name: gofs.MustName(r.name), Info: info}
		}
		slices.SortFunc(expected, func(a, b gofs.Entry) int {
			return strings.Compare(a.Name.String(), b.Name.String())
		})

		// Interrupt both the first scan and a scan after publication.
		cancelScan := func() {
			if !interrupt(t, count/2, func(c context.Context) error {
				d, err := peer.OpenDir(c, gofs.Root())
				if d != nil {
					check(t, d.Close())
					t.Fatal("published interrupted snapshot")
				}
				return err
			}) {
				t.Fatal("missed cancellation")
			}
		}
		cancelScan()
		scan := func(root gofs.FS) {
			d, err := root.OpenDir(ctx, gofs.Root())
			if err != nil {
				t.Error(err)
				return
			}
			got, err := d.ReadDir(ctx, 0)
			if err != nil || !slices.Equal(got, expected) {
				t.Errorf("inconsistent snapshot of %d entries: %v", count, err)
			}
			clear(got) // The caller owns every returned batch.
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		}
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i%2 == 0 {
					scan(v)
				} else {
					scan(peer)
				}
			}()
		}
		wg.Wait()
		check(t, v.Close())
		cancelScan()
		scan(peer)
		check(t, peer.Close())
	}
}

// acquire loads the root before walking components. Retire the parent
// from the first context check during the walk, deterministically between
// that load and handoff. The callback must not run under a view lock.
type retiringContext struct {
	context.Context
	once   sync.Once
	retire func()
}

func (c *retiringContext) Err() error {
	c.once.Do(c.retire)
	return c.Context.Err()
}

func TestRetireDuringAcquisition(t *testing.T) {
	for _, p := range profiles {
		t.Run(p.suffix, func(t *testing.T) {
			data := image(t, p, regular("d/f", "original"))
			newParent := func() (gofs.FS, context.Context) {
				v := open(t, p.format, data, fsarchive.Limits{})
				return v, &retiringContext{Context: ctx, retire: func() { check(t, v.Close()) }}
			}
			assertClosed := func(v gofs.FS) {
				_, err := v.Lstat(ctx, gofs.Root())
				want(t, err, gofs.ErrClosed)
			}
			v, c := newParent()
			f, err := v.Open(c, gofs.MustPath("/d/f"), gofs.OpenOptions{})
			check(t, err)
			assertClosed(v)
			contents(t, f, "original")

			v, c = newParent()
			sub, err := v.Sub(c, gofs.MustPath("/d"))
			check(t, err)
			assertClosed(v)
			contents(t, file(t, sub, "/f"), "original")
			check(t, sub.Close())

			v, c = newParent()
			dir, err := v.OpenDir(c, gofs.MustPath("/d"))
			check(t, err)
			assertClosed(v)
			batch, err := dir.ReadDir(ctx, 1)
			check(t, err)
			if len(batch) != 1 || batch[0].Name.String() != "f" {
				t.Fatal(batch)
			}
			check(t, dir.Close())
		})
	}
}

// All contenders keep successful handles alive until the last open has
// returned. Each round must grant exactly the shared number of slots.
func TestConcurrentDecoderLimit(t *testing.T) {
	const slots, contenders = 3, 24
	data := image(t, profiles[3], regular("d/f", "original"))
	root := open(t, fsarchive.ZIP, data, fsarchive.Limits{MaxDecoders: slots})
	sub, err := root.Sub(ctx, gofs.MustPath("/d"))
	check(t, err)
	type result struct {
		f   gofs.File
		err error
	}
	for range 3 {
		start := make(chan struct{})
		results := make(chan result, contenders)
		for i := range contenders {
			v, p := root, gofs.MustPath("/d/f")
			if i%2 == 0 {
				v, p = sub, gofs.MustPath("/f")
			}
			go func() {
				<-start
				f, err := v.Open(ctx, p, gofs.OpenOptions{})
				results <- result{f, err}
			}()
		}
		close(start)
		var granted []gofs.File
		for range contenders {
			got := <-results
			if got.f == nil {
				want(t, got.err, fsarchive.ErrLimit)
				continue
			}
			check(t, got.err)
			granted = append(granted, got.f)
		}
		if len(granted) != slots {
			t.Fatalf("granted %d decoders, want %d", len(granted), slots)
		}
		for _, f := range granted {
			contents(t, f, "original")
		}
	}
	check(t, sub.Close())
	check(t, root.Close())
}
