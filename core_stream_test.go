package gofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// Run the same cases on memory, a host directory, and each mount fixture.
// Each case owns its fresh view and the files it creates in that view.
func checkStreamContracts(t *testing.T, fresh func(*testing.T, string) gofs.FS) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		check func(*testing.T, gofs.FS)
	}{
		{"default-read", checkDefaultRead},
		{"empty-directory", checkEmptyDirectory},
		{"resume-directory", checkResumeDirectory},
		{"overwrite", checkOverwrite},
		{"truncate-append", checkTruncateAppend},
		{"coherent-cursors", checkCoherentCursors},
		{"denied-write", checkDeniedWritePreservesCursorAndContents},
		{"denied-read", checkDeniedReadPreservesWriteCursor},
		{"empty-read-denied", checkWriteOnlyEmptyReads},
		{"concurrent-append", checkConcurrentAppend},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t, fresh(t, tc.name))
		})
	}
}

// Exercise every combination of access, creation and guarantee flags
// on both vacant and occupied names. Each case gets a fresh root.
func checkOpenFlags(t *testing.T, fresh func(*testing.T) gofs.FS) {
	t.Helper()
	for bits := 0; bits < 256; bits++ {
		opts := gofs.OpenOptions{
			Read:        bits&1 != 0,
			Write:       bits&2 != 0,
			Create:      bits&4 != 0,
			Exclusive:   bits&8 != 0,
			Truncate:    bits&16 != 0,
			Append:      bits&32 != 0,
			RegularOnly: bits&64 != 0,
			Coherent:    bits&128 != 0,
		}
		for _, occupied := range []bool{false, true} {
			t.Run(fmt.Sprintf("%08b/occupied=%t", bits, occupied), func(t *testing.T) {
				checkOpen(t, fresh(t), opts, occupied)
			})
		}
	}
}

func checkOpen(t *testing.T, v gofs.FS, opts gofs.OpenOptions, occupied bool) {
	ownHandle(t, v)
	if occupied {
		writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("old"))
	}
	var want error
	switch {
	case opts.Exclusive && !opts.Create,
		!opts.Write && (opts.Truncate || opts.Append):
		want = gofs.ErrInvalidOptions
	case occupied && opts.Exclusive:
		want = gofs.ErrExist
	case !occupied && !opts.Create:
		want = gofs.ErrNotExist
	}
	h, err := v.Open(ctx, filePath, opts)
	if want != nil {
		if h != nil {
			ownHandle(t, h)
		}
		if h != nil || !errors.Is(err, want) {
			t.Fatalf("Open(%+v) = (%T, %v), want (nil, %v)", opts, h, err, want)
		}
		checkClass(t, err, want, gofs.EffectNone)
		info, err := v.Lstat(ctx, filePath)
		if !occupied {
			checkClass(t, err, gofs.ErrNotExist, gofs.EffectNone)
			if info != (gofs.Info{}) {
				t.Fatalf("missing file returned metadata %+v", info)
			}
			return
		}
		if err != nil || !info.SizeKnown || info.Size != 3 {
			t.Fatalf("Lstat after refused open = %+v, %v, want original size 3", info, err)
		}
		f := openFile(t, v, gofs.OpenOptions{Read: true})
		checkRemaining(t, f, "old")
		return
	}
	if err != nil || h == nil {
		t.Fatalf("Open(%+v) = (%T, %v), want an open file", opts, h, err)
	}
	closeFile := ownHandle(t, h)
	buf := []byte{0xfe}
	n, err := h.Read(buf)
	switch {
	case !opts.Read && opts.Write:
		if n != 0 || err != gofs.ErrPermission || buf[0] != 0xfe {
			t.Fatalf("write-only read = %d, %v, buffer %x, want denial and unchanged buffer", n, err, buf)
		}
	case occupied && !opts.Truncate:
		if n != 1 || err != nil || buf[0] != 'o' {
			t.Fatalf("initial read = %d, %v, buffer %q, want first byte 'o'", n, err, buf)
		}
	default:
		if n != 0 || err != io.EOF {
			t.Fatalf("empty file read = %d, %v, want 0, EOF", n, err)
		}
	}
	n, err = h.Write(nil)
	var writeErr error
	if !opts.Write {
		writeErr = gofs.ErrPermission
	}
	if n != 0 || !errors.Is(err, writeErr) {
		t.Fatalf("Write(nil) = %d, %v, want 0, %v", n, err, writeErr)
	}
	closeFile()
	if n, err = h.Read(nil); n != 0 || err != gofs.ErrClosed {
		t.Fatalf("read after close = %d, %v, want 0, ErrClosed", n, err)
	}
	if n, err = h.Write(nil); n != 0 || err != gofs.ErrClosed {
		t.Fatalf("write after close = %d, %v, want 0, ErrClosed", n, err)
	}
	if err = h.Close(); err != gofs.ErrClosed {
		t.Fatalf("second close = %v, want ErrClosed", err)
	}
	// A successful open and close can change existing bytes only if the
	// caller requested truncation. Reopen even for write-only handles.
	wantData := ""
	if occupied && !opts.Truncate {
		wantData = "old"
	}
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
	checkRemaining(t, reader, wantData)
}

// Read and write share one cursor. Overwriting only the middle of an
// existing file must preserve the bytes on either side.
func checkOverwrite(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("abcde"))
	rw := openFile(t, v, gofs.OpenOptions{Read: true, Write: true})
	var first [1]byte
	if n, err := rw.Read(first[:]); n != 1 || err != nil || first[0] != 'a' {
		t.Fatalf("initial read = %d, %q, %v", n, first, err)
	}
	writeBytes(t, rw, []byte("XY"))
	checkRemaining(t, rw, "de")
	reader := openFile(t, v, gofs.OpenOptions{})
	checkRemaining(t, reader, "aXYde")
}

func checkEmptyDirectory(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	ownHandle(t, d)
	for _, limit := range []int{0, -1, 0} {
		entries, err := d.ReadDir(ctx, limit)
		if entries == nil || len(entries) != 0 || err != nil {
			t.Fatalf("ReadDir(%d) = %#v, %v", limit, entries, err)
		}
		if data, err := json.Marshal(entries); string(data) != "[]" || err != nil {
			t.Fatalf("empty listing = %s, %v", data, err)
		}
		if b, err := d.ReadDir(ctx, 1); len(b) != 0 || err != io.EOF {
			t.Fatal(b, err)
		}
	}
}

func checkResumeDirectory(t *testing.T, v gofs.FS) {
	closeView := ownHandle(t, v)
	want := make(map[gofs.Name]int64)
	// Distinguish raw bytes from literal escapes without assuming scan order.
	for i, raw := range []string{"\xff", "%FF", "a%2Fb", "a\\b", "a\nb"} {
		p := gofs.MustPath("/" + raw)
		f, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: true, Write: true})
		if err != nil {
			t.Fatal(err)
		}
		closeFile := ownHandle(t, f)
		writeBytes(t, f, make([]byte, i+1))
		closeFile()
		want[gofs.MustName(raw)] = int64(i + 1)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	closeDir := ownHandle(t, d)
	closeView()
	first, err := d.ReadDir(ctx, 1)
	if err != nil || len(first) != 1 {
		t.Fatalf("first entry = %v, %v", first, err)
	}
	canceled, cancel := context.WithCancelCause(ctx)
	cancel(gofs.ErrNotExist)
	if b, err := d.ReadDir(canceled, 0); len(b) != 0 || !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrNotExist) {
		t.Fatalf("canceled collection = %v, %v", b, err)
	} else {
		checkClass(t, err, nil, gofs.EffectNone)
	}
	rest, err := d.ReadDir(ctx, -1)
	if err != nil || len(rest) != len(want)-1 {
		t.Fatalf("resumed collection = %v, %v", rest, err)
	}
	if b, err := d.ReadDir(canceled, 1); len(b) != 0 || err != io.EOF {
		t.Fatalf("after exhaustion = %v, %v", b, err)
	}
	closeDir()
	// Both batches must still describe exactly the original files.
	for _, e := range append(first, rest...) {
		size, ok := want[e.Name]
		if !ok || !e.Info.IsRegular() || !e.Info.SizeKnown || e.Info.Size != size {
			t.Fatalf("unexpected entry %q with metadata %+v", e.Name, e.Info)
		}
		delete(want, e.Name)
	}
}

func checkTruncateAppend(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	peer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Append: true, Coherent: true})
	writeBytes(t, peer, []byte("old"))
	rw := openFile(t, v, gofs.OpenOptions{Read: true, Write: true, Append: true, Coherent: true})
	var first [1]byte
	if n, err := rw.Read(first[:]); n != 1 || err != nil || first[0] != 'o' {
		t.Fatalf("initial append read = %d, %q, %v", n, first, err)
	}
	// An empty append must leave the shared cursor at the read position.
	for _, p := range [][]byte{nil, {}} {
		writeBytes(t, rw, p)
	}
	if n, err := rw.Read(first[:]); n != 1 || err != nil || first[0] != 'l' {
		t.Fatalf("read after empty append = %d, %q, %v", n, first, err)
	}
	writeBytes(t, rw, []byte("!"))
	if n, err := rw.Read(first[:]); n != 0 || err != io.EOF {
		t.Fatalf("read after own append = %d, %v", n, err)
	}
	writeBytes(t, peer, []byte("?"))
	if n, err := rw.Read(first[:]); n != 1 || err != nil || first[0] != '?' {
		t.Fatalf("read after peer append = %d, %q, %v", n, first, err)
	}
	checkRemaining(t, openFile(t, v, gofs.OpenOptions{Coherent: true}), "old!?")
	reader := openFile(t, v, gofs.OpenOptions{Coherent: true})
	opts := gofs.OpenOptions{Write: true, Truncate: true, Append: true, Coherent: true}
	f := openFile(t, v, opts)
	checkRemaining(t, reader, "")
	writeBytes(t, peer, []byte("a"))
	writeBytes(t, f, []byte("b"))
	writeBytes(t, peer, []byte("c"))
	writeBytes(t, f, []byte("d"))
	checkRemaining(t, reader, "abcd")
}

func checkCoherentCursors(t *testing.T, v gofs.FS) {
	closeRoot := ownHandle(t, v)
	child, err := v.Sub(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	closeChild := ownHandle(t, child)
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Coherent: true})
	writeBytes(t, writer, []byte("abc"))
	reader := openFile(t, child, gofs.OpenOptions{Read: true, Coherent: true})
	second := openFile(t, v, gofs.OpenOptions{})
	var b [1]byte
	for _, f := range []gofs.File{reader, second} {
		if n, err := f.Read(nil); n != 0 || err != nil {
			t.Fatalf("empty read = %d, %v", n, err)
		}
		if n, err := f.Read(b[:]); n != 1 || err != nil || b[0] != 'a' {
			t.Fatal(n, err, b)
		}
	}
	closeRoot()
	openFile(t, child, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
	if n, err := reader.Read(b[:]); n != 0 || err != io.EOF {
		t.Fatal(n, err)
	}
	writeBytes(t, writer, []byte("d"))
	appender := openFile(t, child, gofs.OpenOptions{Append: true, Write: true, Coherent: true})
	writeBytes(t, appender, []byte("ef"))
	closeChild()
	checkRemaining(t, reader, "\x00\x00def")
}

func checkDeniedWritePreservesCursorAndContents(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true})
	writeBytes(t, writer, []byte("abc"))
	reader := openFile(t, v, gofs.OpenOptions{})
	var first [1]byte
	if n, err := reader.Read(first[:]); n != 1 || err != nil || first[0] != 'a' {
		t.Fatalf("first read = (%d, %v, %q), want (1, nil, a)", n, err, first)
	}
	p := []byte("xy")
	n, err := reader.Write(p)
	if n != 0 || !errors.Is(err, gofs.ErrPermission) || string(p) != "xy" {
		t.Fatalf("denied write = (%d, %v), input %q", n, err, p)
	}
	checkClass(t, err, gofs.ErrPermission, gofs.EffectNone)
	checkRemaining(t, reader, "bc")
	fresh := openFile(t, v, gofs.OpenOptions{Read: true})
	checkRemaining(t, fresh, "abc")
}

func checkDeniedReadPreservesWriteCursor(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true})
	writeBytes(t, writer, []byte("a"))
	p := []byte("sentinel")
	n, err := writer.Read(p)
	if n != 0 || !errors.Is(err, gofs.ErrPermission) || string(p) != "sentinel" {
		t.Fatalf("denied read = (%d, %v), buffer %q", n, err, p)
	}
	checkClass(t, err, gofs.ErrPermission, gofs.EffectNone)
	writeBytes(t, writer, []byte("b"))
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
	checkRemaining(t, reader, "ab")
}

func checkWriteOnlyEmptyReads(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	atEOF := openFile(t, v, gofs.OpenOptions{Write: true, Create: true})
	writeBytes(t, atEOF, []byte("a"))
	beforeEOF := openFile(t, v, gofs.OpenOptions{Write: true})
	for _, f := range []gofs.File{atEOF, beforeEOF} {
		for _, p := range [][]byte{nil, {}} {
			n, err := f.Read(p)
			if n != 0 || !errors.Is(err, gofs.ErrPermission) {
				t.Fatalf("Read(%#v) = (%d, %v), want (0, ErrPermission)", p, n, err)
			}
			checkClass(t, err, gofs.ErrPermission, gofs.EffectNone)
		}
	}
	writeBytes(t, beforeEOF, []byte("b"))
	writeBytes(t, atEOF, []byte("c"))
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
	checkRemaining(t, reader, "bc")
}

func checkConcurrentAppend(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	const writers, blocks, size = 16, 8, 32
	const total = writers * blocks * size
	var handles [writers]gofs.File
	for i := range handles {
		handles[i] = openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Append: true, Coherent: true})
	}

	start := make(chan struct{})
	var group sync.WaitGroup
	for i, h := range handles {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			for j := range blocks {
				block := bytes.Repeat([]byte{byte(i*blocks + j)}, size)
				if n, err := h.Write(block); err != nil || n != len(block) {
					t.Errorf("writer %d, block %d: append = %d, %v", i, j, n, err)
					return
				}
			}
		}()
	}
	close(start)
	// Both metadata observations should see complete blocks. Without
	// truncation, the directory entry cannot be smaller than the prior stat.
	for range writers * blocks {
		info, err := v.Lstat(ctx, filePath)
		if err != nil || !info.SizeKnown || info.Size < 0 || info.Size > total || info.Size%size != 0 {
			t.Error("stat during append", info, err)
			break
		}
		d, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Error("open directory during append", err)
			break
		}
		entries, err := d.ReadDir(ctx, 1)
		if err != nil || len(entries) != 1 || entries[0].Name.String() != "file" || !entries[0].Info.SizeKnown ||
			entries[0].Info.Size < info.Size || entries[0].Info.Size > total || entries[0].Info.Size%size != 0 {
			t.Error("directory entry during append", entries, err)
		}
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}
	group.Wait()
	reader := openFile(t, v, gofs.OpenOptions{Read: true, Coherent: true})
	content, err := io.ReadAll(io.LimitReader(reader, total+1))
	if err != nil || len(content) != total {
		t.Fatalf("read after append = %d bytes, %v, want %d bytes", len(content), err, total)
	}
	// Writers can interleave in any order, but each writer's sequence
	// must appear exactly once, in order and with every block intact.
	var seen [writers]int
	for len(content) > 0 {
		tag := content[0]
		i, j := int(tag)/blocks, int(tag)%blocks
		if i >= writers || j != seen[i] || !bytes.Equal(content[:size], bytes.Repeat([]byte{tag}, size)) {
			t.Fatalf("invalid append block %x after %v", content[:size], seen)
		}
		seen[i]++
		content = content[size:]
	}
}

func checkDefaultRead(t *testing.T, v gofs.FS) {
	ownHandle(t, v)
	for _, opts := range []gofs.OpenOptions{{Append: true}, {Truncate: true}, {Exclusive: true}} {
		if err := opts.Validate(); err != gofs.ErrInvalidOptions {
			t.Fatalf("Validate(%+v) = %v", opts, err)
		}
	}
	if info, err := v.Lstat(ctx, filePath); !errors.Is(err, gofs.ErrNotExist) || info.Kind != gofs.KindUnknown {
		t.Fatalf("missing Lstat = %+v, %v", info, err)
	}
	if f, err := v.Open(ctx, filePath, gofs.OpenOptions{}); f != nil || !errors.Is(err, gofs.ErrNotExist) {
		t.Fatal(f, err)
	}
	reader := openFile(t, v, gofs.OpenOptions{Create: true, Exclusive: true, Coherent: true})
	if n, err := reader.Write([]byte("bad")); n != 0 || !errors.Is(err, gofs.ErrPermission) {
		t.Fatal(n, err)
	}
	writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Coherent: true}), []byte("ok"))
	for _, f := range []gofs.File{reader, openFile(t, v, gofs.OpenOptions{})} {
		checkRemaining(t, f, "ok")
	}
}
