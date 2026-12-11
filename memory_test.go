package gofs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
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

func TestMemoryCoherentCursors(t *testing.T) {
	v := gofs.NewMemory()
	child, err := v.Sub(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Coherent: true})
	writeBytes(t, writer, []byte("abc"))
	reader := openFile(t, child, gofs.OpenOptions{Read: true, Coherent: true})
	second := openFile(t, v, gofs.OpenOptions{Read: true})
	var b [1]byte
	for _, f := range []gofs.File{reader, second} {
		if n, err := f.Read(nil); n != 0 || err != nil {
			t.Fatalf("empty read = %d, %v", n, err)
		}
		if n, err := f.Read(b[:]); n != 1 || err != nil || b[0] != 'a' {
			t.Fatal(n, err, b)
		}
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
	openFile(t, child, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
	if n, err := reader.Read(b[:]); n != 0 || err != io.EOF {
		t.Fatal(n, err)
	}
	writeBytes(t, writer, []byte("d"))
	appender := openFile(t, child, gofs.OpenOptions{Append: true, Write: true, Coherent: true})
	writeBytes(t, appender, []byte("ef"))
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	if err != nil || string(got) != "\x00\x00def" {
		t.Fatalf("read after truncate/growth = %q, %v", got, err)
	}
	if _, err := gofs.NewMemory().Lstat(ctx, filePath); err != gofs.ErrNotExist {
		t.Fatal(err)
	}
}

func TestMemoryDeniedWritePreservesCursorAndContents(t *testing.T) {
	v := gofs.NewMemory()
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true})
	writeBytes(t, writer, []byte("abc"))
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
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
	if got, err := io.ReadAll(reader); err != nil || string(got) != "bc" {
		t.Fatalf("read after denial = (%q, %v), want (bc, nil)", got, err)
	}
	fresh := openFile(t, v, gofs.OpenOptions{Read: true})
	if got, err := io.ReadAll(fresh); err != nil || string(got) != "abc" {
		t.Fatalf("file after denial = (%q, %v), want (abc, nil)", got, err)
	}
}

func TestMemoryDeniedReadPreservesWriteCursor(t *testing.T) {
	v := gofs.NewMemory()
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
	if got, err := io.ReadAll(reader); err != nil || string(got) != "ab" {
		t.Fatalf("contents after denied read and second write = (%q, %v), want (ab, nil)", got, err)
	}
}

func TestMemoryWriteOnlyEmptyReads(t *testing.T) {
	v := gofs.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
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
	if data, err := io.ReadAll(reader); err != nil || string(data) != "bc" {
		t.Fatalf("contents after writes at both cursors = (%q, %v), want (bc, nil)", data, err)
	}
}

func TestMemoryAcquisitionRaces(t *testing.T) {
	const workers = 32
	for _, raceClose := range []bool{false, true} {
		v := gofs.NewMemory()
		child, err := v.Sub(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		files := make(chan gofs.File, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				f, err := v.Open(ctx, filePath, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
				if err == nil {
					files <- f
					return
				}
				if f != nil || !(err == gofs.ErrExist || raceClose && err == gofs.ErrClosed) {
					t.Error(f, err)
				}
			}()
		}
		close(start)
		if raceClose {
			if err := v.Close(); err != nil {
				t.Fatal(err)
			}
		}
		wg.Wait()
		close(files)
		count := len(files)
		if count > 1 || !raceClose && count != 1 {
			t.Fatal("successful reservations", count)
		}
		for f := range files {
			writeBytes(t, f, []byte("reserved"))
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		info, err := child.Lstat(ctx, filePath)
		if count == 1 && (err != nil || info.Size != 8) || count == 0 && err != gofs.ErrNotExist {
			t.Fatal(info, err)
		}

		// Every racing close observes one retirement of the child.
		results := make(chan error, workers)
		for i := 0; i < workers; i++ {
			go func() { results <- child.Close() }()
		}
		success := 0
		for i := 0; i < workers; i++ {
			if err := <-results; err == nil {
				success++
			} else if err != gofs.ErrClosed {
				t.Fatal(err)
			}
		}
		if success != 1 {
			t.Fatal(success)
		}
	}
}

func TestMemoryDirectoryAcquisitionRaces(t *testing.T) {
	for _, method := range []struct {
		name    string
		acquire func(gofs.FS) (io.Closer, error)
	}{
		{"OpenDir", func(v gofs.FS) (io.Closer, error) { return v.OpenDir(ctx, gofs.Root()) }},
		{"Sub", func(v gofs.FS) (io.Closer, error) { return v.Sub(ctx, gofs.Root()) }},
	} {
		t.Run(method.name, func(t *testing.T) {
			v := gofs.NewMemory()
			writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("data"))
			want := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, Size: 4, SizeKnown: true}
			before, err := method.acquire(v)
			if err != nil || before == nil {
				t.Fatalf("acquisition before close = (%v, %v)", before, err)
			}

			const workers = 16
			type acquisition struct {
				handle io.Closer
				err    error
			}
			results := make(chan acquisition, workers)
			start := make(chan struct{})
			var ready sync.WaitGroup
			ready.Add(workers)
			for range workers {
				go func() {
					ready.Done()
					<-start
					handle, err := method.acquire(v)
					results <- acquisition{handle, err}
				}()
			}
			ready.Wait()
			close(start)
			if err := v.Close(); err != nil {
				t.Error(err)
			}

			check := func(handle io.Closer, err error) {
				t.Helper()
				if handle != nil {
					defer func() {
						if err := handle.Close(); err != nil {
							t.Error(err)
						}
					}()
				}
				if err != nil {
					if handle != nil || !errors.Is(err, gofs.ErrClosed) {
						t.Errorf("acquisition racing close = (%v, %v), want nil and ErrClosed", handle, err)
						return
					}
					code, effect := gofs.Classify(err)
					if code != gofs.ErrClosed || effect != gofs.EffectNone {
						t.Errorf("Classify(%v) = (%v, %v), want ErrClosed / EffectNone", err, code, effect)
					}
					return
				}
				switch h := handle.(type) {
				case gofs.Dir:
					entries, err := h.ReadDir(ctx, 1)
					if err != nil || len(entries) != 1 || entries[0] != (gofs.Entry{Name: gofs.MustName("file"), Info: want}) {
						t.Errorf("snapshot after closing the view = (%+v, %v)", entries, err)
					}
				case gofs.FS:
					if info, err := h.Lstat(ctx, filePath); err != nil || info != want {
						t.Errorf("subview stat after closing the parent = (%+v, %v)", info, err)
					}
				default:
					t.Errorf("successful acquisition returned %T", handle)
				}
			}
			check(before, nil)
			after, err := method.acquire(v)
			if err == nil {
				t.Error("acquisition after closing the view succeeded")
			}
			check(after, err)
			for range workers {
				r := <-results
				check(r.handle, r.err)
			}
		})
	}
}

func openMemoryDirectorySnapshot(t *testing.T, spellings []string) (gofs.Dir, []gofs.Entry) {
	t.Helper()
	v := gofs.NewMemory()
	names := make(map[gofs.Name]bool)
	var want []gofs.Entry
	info := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, Size: 1, SizeKnown: true}
	for _, spelling := range spellings {
		name, err := gofs.ParseName(spelling)
		if err != nil || names[name] {
			continue
		}
		names[name] = true
		want = append(want, gofs.Entry{Name: name, Info: info})
		path, err := gofs.Root().Child(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := v.Open(ctx, path, gofs.OpenOptions{Create: true, Write: true})
		if err != nil {
			t.Fatal(err)
		}
		writeBytes(t, f, []byte{1})
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	// Neither later creation nor truncation may change the snapshot.
	for _, entry := range want {
		path := gofs.MustPath("/" + entry.Name.String())
		f, err := v.Open(ctx, path, gofs.OpenOptions{Write: true, Truncate: true})
		if err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	extra := "extra"
	for names[gofs.MustName(extra)] {
		extra += "_"
	}
	later, err := v.Open(ctx, gofs.MustPath("/"+extra), gofs.OpenOptions{Create: true, Exclusive: true, Write: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = later.Close(); err != nil {
		t.Fatal(err)
	}
	if err = v.Close(); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(want, func(a, b gofs.Entry) int {
		return strings.Compare(a.Name.String(), b.Name.String())
	})
	return d, want
}

func TestMemoryDirectoryInvalidLimits(t *testing.T) {
	d, want := openMemoryDirectorySnapshot(t, []string{"b", "a"})
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	if batch, err := d.ReadDir(ctx, 1); err != nil || !slices.Equal(batch, want[:1]) {
		t.Fatalf("first batch = (%+v, %v), want %+v", batch, err, want[:1])
	}
	for _, limit := range []int{-1, math.MinInt} {
		batch, err := d.ReadDir(ctx, limit)
		if len(batch) != 0 || !errors.Is(err, gofs.ErrInvalidOptions) {
			t.Fatalf("ReadDir(%d) = (%+v, %v), want no entries and ErrInvalidOptions", limit, batch, err)
		}
		checkClass(t, err, gofs.ErrInvalidOptions, gofs.EffectNone)
	}
	if batch, err := d.ReadDir(ctx, 1); err != nil || !slices.Equal(batch, want[1:]) {
		t.Fatalf("batch after invalid limits = (%+v, %v), want %+v", batch, err, want[1:])
	}
	if batch, err := d.ReadDir(ctx, 1); len(batch) != 0 || err != io.EOF {
		t.Fatalf("read past the end = (%+v, %v), want no entries and EOF", batch, err)
	}
}

func checkDirOrder(t *testing.T, spellings []string, batch int, operations []byte) {
	t.Helper()
	d, want := openMemoryDirectorySnapshot(t, spellings)
	var closed bool
	defer func() {
		if !closed {
			if err := d.Close(); err != nil {
				t.Error(err)
			}
		}
	}()

	why := errors.New("stop directory scan")
	canceled, cancel := context.WithCancelCause(ctx)
	cancel(why)
	var typedNil *pointerContext
	contexts := [...]context.Context{ctx, nil, typedNil, canceled}
	var terminal error
	var offset int
	var batches [][]gofs.Entry
	read := func(c context.Context, limit int) {
		t.Helper()
		entries, err := d.ReadDir(c, limit)
		var wantErr error
		switch {
		case c == nil || c == typedNil || limit <= 0:
			wantErr = gofs.ErrInvalidOptions
		case closed:
			wantErr = gofs.ErrClosed
		case terminal != nil:
			wantErr = terminal
		case c == canceled:
			if len(entries) != 0 || !errors.Is(err, context.Canceled) || !errors.Is(err, why) {
				t.Fatalf("canceled ReadDir(%d) = (%+v, %v), want no entries and cancellation with cause", limit, entries, err)
			}
			checkClass(t, err, nil, gofs.EffectNone)
			terminal = err
			return
		case offset == len(want):
			terminal, wantErr = io.EOF, io.EOF
		default:
			if err != nil || len(entries) == 0 || len(entries) > min(limit, len(want)-offset) ||
				!slices.Equal(entries, want[offset:offset+len(entries)]) {
				t.Fatalf("ReadDir(%d) at entry %d = (%+v, %v), remaining entries %+v", limit, offset, entries, err, want[offset:])
			}
			offset += len(entries)
			batches = append(batches, entries)
			grown := append(entries, gofs.Entry{})
			grown[len(entries)].Name = gofs.MustName("replacement")
			return
		}
		if len(entries) != 0 || err != wantErr {
			t.Fatalf("ReadDir(%T, %d) at entry %d = (%+v, %v), want no entries and %v", c, limit, offset, entries, err, wantErr)
		}
	}
	closeCursor := func() {
		t.Helper()
		var wantErr error
		if closed {
			wantErr = gofs.ErrClosed
		}
		if err := d.Close(); err != wantErr {
			t.Fatalf("Close() = %v, want %v", err, wantErr)
		}
		closed = true
	}

	read(ctx, 0)
	// Each pair chooses a context or close, followed by a signed batch limit.
	operations = operations[:min(len(operations), 128)]
	for i := 0; i+1 < len(operations); i += 2 {
		action := int(operations[i]) % (len(contexts) + 1)
		if action == len(contexts) {
			closeCursor()
		} else {
			read(contexts[action], int(int8(operations[i+1])))
		}
	}
	for !closed && terminal == nil {
		read(ctx, batch)
	}
	read(canceled, 1)
	read(ctx, 1)
	if !closed {
		closeCursor()
	}
	read(ctx, 1)
	closeCursor()
	// Batches remain caller-owned after subsequent reads and close.
	for i, entries := range batches {
		if !slices.Equal(entries, want[:len(entries)]) {
			t.Fatalf("retained batch %d = %+v, want %+v", i, entries, want[:len(entries)])
		}
		want = want[len(entries):]
	}
}

func FuzzMemoryDirectory(f *testing.F) {
	f.Add([]byte{}, uint8(0), []byte{})
	f.Add([]byte("b\x00\xff\x00a\x00//."), uint8(0), []byte{})
	// Read a batch, reject invalid arguments, resume, and latch cancellation.
	f.Add([]byte("a\x00a\xff\x00b\x00é\x00e\u0301"), uint8(10), []byte{0, 1, 0, 255, 1, 1, 2, 1, 3, 0, 0, 1, 3, 1, 0, 1})
	// Close early, then check argument validation and a valid read.
	f.Add([]byte("a\x00b"), uint8(0), []byte{0, 1, 4, 0, 2, 1, 0, 1})
	f.Fuzz(func(t *testing.T, names []byte, limit uint8, operations []byte) {
		if len(names) > 512 {
			names = names[:512]
		}
		checkDirOrder(t, strings.Split(string(names), "\x00"), int(limit)+1, operations)
	})
}

type pointerContext struct{ context.Context }

type callbackContext struct {
	context.Context
	onDone, onValue func()
}

func (c callbackContext) Done() <-chan struct{} {
	if c.onDone != nil {
		c.onDone()
	}
	return c.Context.Done()
}

func (c callbackContext) Value(key any) any {
	if c.onValue != nil {
		c.onValue()
	}
	return c.Context.Value(key)
}

func TestMemoryContextCanCloseView(t *testing.T) {
	for _, method := range []string{"Done", "Value"} {
		t.Run(method, func(t *testing.T) {
			v := gofs.NewMemory()
			sibling, err := v.Sub(ctx, gofs.Root())
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				file     gofs.File
				openErr  error
				closeErr error
			}
			why := errors.New("cancel before creation")
			done := make(chan result, 1)
			go func() {
				r := result{closeErr: errors.New("context did not close the view")}
				retire := func() { r.closeErr = v.Close() }
				c := callbackContext{Context: ctx, onDone: retire}
				if method == "Value" {
					canceled, cancel := context.WithCancelCause(ctx)
					cancel(why)
					c = callbackContext{Context: canceled, onValue: retire}
				}
				r.file, r.openErr = v.Open(c, filePath, gofs.OpenOptions{Write: true, Create: true})
				done <- r
			}()
			select {
			case r := <-done:
				if r.file != nil || r.closeErr != nil {
					t.Fatalf("Open = (%v, %v), Close = %v", r.file, r.openErr, r.closeErr)
				}
				if method == "Done" && r.openErr != gofs.ErrClosed {
					t.Fatalf("Open = %v, want ErrClosed", r.openErr)
				}
				if method == "Value" && (!errors.Is(r.openErr, context.Canceled) || !errors.Is(r.openErr, why)) {
					t.Fatalf("Open = %v, want cancellation with cause %v", r.openErr, why)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Open blocked while its context closed the view")
			}
			if _, err := sibling.Lstat(ctx, filePath); err != gofs.ErrNotExist {
				t.Fatal(err)
			}
			if err := sibling.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMemoryContextAndLifetime(t *testing.T) {
	v := gofs.NewMemory()
	for _, name := range []string{"/a", "/b"} {
		f, err := v.Open(ctx, gofs.MustPath(name), gofs.OpenOptions{Write: true, Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	var typedNil *pointerContext
	for _, bad := range []context.Context{nil, typedNil} {
		if f, err := v.Open(bad, filePath, gofs.OpenOptions{Write: true, Create: true}); f != nil || err != gofs.ErrInvalidOptions {
			t.Fatal(f, err)
		}
		if entries, err := d.ReadDir(bad, 1); entries != nil || err != gofs.ErrInvalidOptions {
			t.Fatal(entries, err)
		}
	}
	why := errors.New("stop")
	canceled, cancel := context.WithCancelCause(ctx)
	cancel(why)
	f, err := v.Open(canceled, filePath, gofs.OpenOptions{Write: true, Create: true})
	if f != nil || !errors.Is(err, why) || !errors.Is(err, context.Canceled) {
		t.Fatal(f, err)
	}
	checkClass(t, err, nil, gofs.EffectNone)
	if _, err = v.Lstat(ctx, filePath); err != gofs.ErrNotExist {
		t.Fatal(err)
	}
	first, err := d.ReadDir(ctx, 1)
	if err != nil || len(first) != 1 || first[0].Name.String() != "a" {
		t.Fatal(first, err)
	}
	entries, terminal := d.ReadDir(canceled, 1)
	if len(entries) != 0 || !errors.Is(terminal, why) || !errors.Is(terminal, context.Canceled) {
		t.Fatal(entries, terminal)
	}
	checkClass(t, terminal, nil, gofs.EffectNone)
	if entries, err = d.ReadDir(ctx, 0); len(entries) != 0 || err != gofs.ErrInvalidOptions {
		t.Fatal(entries, err)
	}
	if entries, err = d.ReadDir(ctx, 1); len(entries) != 0 || err != terminal {
		t.Fatal(entries, err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	if first[0].Name.String() != "a" {
		t.Fatal("closing the failed cursor changed an earlier batch", first)
	}
	if _, err = d.ReadDir(ctx, 1); err != gofs.ErrClosed {
		t.Fatal(err)
	}
	ordinary, stop := context.WithCancel(ctx)
	stop()
	if sub, err := v.Sub(ordinary, gofs.Root()); sub != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(sub, err)
	}
	if err = v.Close(); err != nil {
		t.Fatal(err)
	}
	if sub, err := v.Sub(canceled, gofs.Root()); sub != nil || err != gofs.ErrClosed {
		t.Fatal(sub, err)
	}
	if d, err := v.OpenDir(ctx, gofs.Path{}); d != nil || err != gofs.ErrInvalidPath {
		t.Fatal(d, err)
	}
	if _, err := v.Lstat(ctx, gofs.Root()); err != gofs.ErrClosed {
		t.Fatal(err)
	}
	if f, err := v.Open(ctx, filePath, gofs.OpenOptions{}); f != nil || err != gofs.ErrInvalidOptions {
		t.Fatal(f, err)
	}
}

func TestMemoryDeadlineCause(t *testing.T) {
	v := gofs.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
	expired, cancel := context.WithDeadlineCause(ctx, time.Unix(0, 0), gofs.ErrNotSupported)
	defer cancel()
	checkDeadline := func(err error) {
		t.Helper()
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, gofs.ErrNotSupported) {
			t.Fatalf("error = %v, want deadline and original cause", err)
		}
		checkClass(t, err, nil, gofs.EffectNone)
	}
	if f, err := v.Open(expired, filePath, gofs.OpenOptions{Write: true, Create: true}); f != nil {
		t.Fatalf("expired Open returned %v, %v", f, err)
	} else {
		checkDeadline(err)
	}
	if _, err := v.Lstat(ctx, filePath); err != gofs.ErrNotExist {
		t.Fatalf("Lstat after expired create = %v", err)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	entries, deadlineErr := d.ReadDir(expired, 1)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
	checkDeadline(deadlineErr)
	if entries, err = d.ReadDir(ctx, 1); len(entries) != 0 || err != deadlineErr {
		t.Fatalf("ReadDir after expired read = %v, %v", entries, err)
	}
}

func TestMemorySecurity(t *testing.T) {
	principal := gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id", ID: "1"}}
	v := gofs.NewMemory()
	opts := gofs.OpenOptions{Read: true, Create: true, Security: gofs.CreateSecurity{Group: principal}}
	if f, err := v.Open(ctx, filePath, opts); f != nil || err != gofs.ErrNotSupported {
		t.Fatal(f, err)
	}
	if _, err := v.Lstat(ctx, filePath); err != gofs.ErrNotExist {
		t.Fatal(err)
	}
	mode := gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.OptionalMode{Set: true, Value: 0400}}
	creator := opts
	creator.Write = true
	creator.Security = mode
	writeBytes(t, openFile(t, v, creator), []byte("keep me"))
	opts.Security = gofs.CreateSecurity{Owner: principal}
	reader := openFile(t, v, opts)
	info, err := v.Lstat(ctx, filePath)
	if err != nil || info.Mode != 0400 || !info.ModeKnown || info.Owner.Set || info.Group.Set {
		t.Fatal(info, err)
	}
	if f, err := v.Open(ctx, filePath, gofs.OpenOptions{Write: true, Truncate: true}); f != nil || err != gofs.ErrPermission {
		t.Fatal(f, err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "keep me" {
		t.Fatalf("file after denied truncation = %q, %v", got, err)
	}
}

func TestMemoryIgnoresUnsetCreationFields(t *testing.T) {
	v := gofs.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
	openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Security: gofs.CreateSecurity{
		Perm:  gofs.OptionalMode{Value: 0400},
		Owner: gofs.OptionalPrincipal{Value: gofs.PrincipalID{Authority: "local", Scheme: "uid", ID: "1"}},
		Group: gofs.OptionalPrincipal{Value: gofs.PrincipalID{Authority: "local", Scheme: "gid", ID: "2"}},
	}})
	want := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true}
	if got, err := v.Lstat(ctx, filePath); err != nil || got != want {
		t.Fatalf("Lstat after creation = (%+v, %v), want (%+v, nil)", got, err, want)
	}
}

func TestMemoryTruncatePreservesCreationMode(t *testing.T) {
	v := gofs.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
	writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Coherent: true,
		Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: 0640}},
	}), []byte("original"))
	reader := openFile(t, v, gofs.OpenOptions{Read: true, Coherent: true})
	openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Truncate: true, Coherent: true,
		Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: 0400}},
	})
	want := gofs.Info{Kind: gofs.KindFile, Mode: 0640, ModeKnown: true, SizeKnown: true}
	if got, err := v.Lstat(ctx, filePath); err != nil || got != want {
		t.Fatalf("Lstat after truncation = (%+v, %v), want (%+v, nil)", got, err, want)
	}
	if data, err := io.ReadAll(reader); err != nil || len(data) != 0 {
		t.Fatalf("read after truncation = (%q, %v), want empty contents", data, err)
	}
}

func TestMemoryCombinedOpenPermissions(t *testing.T) {
	for _, mode := range []gofs.Mode{0200, 0400} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			v := gofs.NewMemory()
			t.Cleanup(func() {
				if err := v.Close(); err != nil {
					t.Error(err)
				}
			})
			// The creating handle supplies the direction that subsequent opens
			// cannot obtain. A second handle supplies the permitted direction.
			createReader := mode == 0200
			creator := openFile(t, v, gofs.OpenOptions{
				Read: createReader, Write: !createReader, Create: true,
				Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: mode}},
			})
			reader, writer := creator, creator
			if createReader {
				writer = openFile(t, v, gofs.OpenOptions{Write: true})
			} else {
				reader = openFile(t, v, gofs.OpenOptions{Read: true})
			}
			writeBytes(t, writer, []byte("original"))
			before, err := v.Lstat(ctx, filePath)
			if err != nil {
				t.Fatal(err)
			}

			file, err := v.Open(ctx, filePath, gofs.OpenOptions{Read: true, Write: true, Truncate: true})
			if file != nil {
				if closeErr := file.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				t.Fatalf("combined open returned a file and %v, want nil and ErrPermission", err)
			}
			if !errors.Is(err, gofs.ErrPermission) {
				t.Fatalf("combined open = %v, want ErrPermission", err)
			}
			checkClass(t, err, gofs.ErrPermission, gofs.EffectNone)
			after, err := v.Lstat(ctx, filePath)
			if err != nil || after != before {
				t.Fatalf("Lstat after refusal = (%+v, %v), want %+v", after, err, before)
			}
			if data, err := io.ReadAll(reader); err != nil || string(data) != "original" {
				t.Fatalf("read after refusal = (%q, %v), want (original, nil)", data, err)
			}
		})
	}
}

func TestMemoryOpenFlags(t *testing.T) {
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
				checkMemoryOpen(t, opts, occupied)
			})
		}
	}
}

func TestMemoryInvalidPolicyPreservesFile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create bool
		policy gofs.CreateSecurity
	}{
		{"mode without create", false, gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true}}},
		{"owner without ID", true, gofs.CreateSecurity{Owner: gofs.OptionalPrincipal{
			Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id"},
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := gofs.NewMemory()
			writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true})
			writeBytes(t, writer, []byte("original"))
			before, err := v.Lstat(ctx, filePath)
			if err != nil {
				t.Fatal(err)
			}
			opts := gofs.OpenOptions{Write: true, Truncate: true, Create: tc.create, Security: tc.policy}
			f, err := v.Open(ctx, filePath, opts)
			if f != nil || !errors.Is(err, gofs.ErrInvalidOptions) {
				t.Fatalf("Open = (%v, %v), want nil and ErrInvalidOptions", f, err)
			}
			checkClass(t, err, gofs.ErrInvalidOptions, gofs.EffectNone)
			after, err := v.Lstat(ctx, filePath)
			if err != nil || after != before {
				t.Fatalf("Lstat after refusal = (%+v, %v), want %+v", after, err, before)
			}
			reader := openFile(t, v, gofs.OpenOptions{Read: true})
			if data, err := io.ReadAll(reader); err != nil || string(data) != "original" {
				t.Fatalf("read after refusal = (%q, %v)", data, err)
			}
		})
	}
}

func TestMemoryDirectoryOrder(t *testing.T) {
	ordered := []string{"A", "a", "aa", "a\xff", "e\u0301", "é", "\xff"}
	reversed := slices.Clone(ordered)
	slices.Reverse(reversed)
	for _, order := range [][]string{ordered, reversed} {
		for _, limit := range []int{1, 2, 3, 10} {
			checkDirOrder(t, order, limit, nil)
		}
	}
	var wide []string
	for i := 31; i >= 0; i-- {
		wide = append(wide, fmt.Sprintf("file-%d", i))
	}
	checkDirOrder(t, wide, 3, nil)
}

func checkMemoryOpen(t *testing.T, opts gofs.OpenOptions, occupied bool) {
	t.Helper()
	v := gofs.NewMemory()
	if occupied {
		writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("old"))
	}
	var want error
	switch {
	case !opts.Read && !opts.Write, opts.Exclusive && !opts.Create,
		!opts.Write && (opts.Truncate || opts.Append), opts.Truncate && opts.Append:
		want = gofs.ErrInvalidOptions
	case occupied && opts.Exclusive:
		want = gofs.ErrExist
	case !occupied && !opts.Create:
		want = gofs.ErrNotExist
	}
	h, err := v.Open(ctx, filePath, opts)
	if err != want || (h == nil) != (want != nil) {
		t.Fatal(opts, occupied, h, err, want)
	}
	if err != nil {
		info, err := v.Lstat(ctx, filePath)
		if occupied && (err != nil || info.Size != 3) || !occupied && err != gofs.ErrNotExist {
			t.Fatal(info, err)
		}
		if occupied {
			f := openFile(t, v, gofs.OpenOptions{Read: true})
			if data, err := io.ReadAll(f); err != nil || string(data) != "old" {
				t.Fatalf("contents after refused Open(%+v) = %q, %v", opts, data, err)
			}
		}
		return
	}
	buf := []byte{0xfe}
	n, err := h.Read(buf)
	switch {
	case !opts.Read:
		if n != 0 || err != gofs.ErrPermission || buf[0] != 0xfe {
			t.Fatal(n, err, buf)
		}
	case occupied && !opts.Truncate:
		if n != 1 || err != nil || buf[0] != 'o' {
			t.Fatal(n, err, buf)
		}
	default:
		if n != 0 || err != io.EOF {
			t.Fatal(n, err)
		}
	}
	n, err = h.Write(nil)
	if n != 0 || opts.Write && err != nil || !opts.Write && err != gofs.ErrPermission {
		t.Fatal(n, err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err = h.Read(nil); n != 0 || err != gofs.ErrClosed {
		t.Fatal(n, err)
	}
	if n, err = h.Write(nil); n != 0 || err != gofs.ErrClosed {
		t.Fatal(n, err)
	}
	if err = h.Close(); err != gofs.ErrClosed {
		t.Fatal(err)
	}
	// A successful open and close can change existing bytes only if the
	// caller requested truncation. Reopen even for write-only handles.
	wantData := ""
	if occupied && !opts.Truncate {
		wantData = "old"
	}
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
	if data, err := io.ReadAll(reader); err != nil || string(data) != wantData {
		t.Fatalf("contents after Open(%+v) and Close = %q, %v, want %q", opts, data, err, wantData)
	}
}

// Replay operations against a byte-slice oracle and independent handles with
// their own access modes, lifetimes, and cursors.
func FuzzMemoryStreams(f *testing.F) {
	f.Add([]byte{0x18}) // A write that survives until the final read.
	f.Add([]byte{0, 1, 2, 3, 4, 5, 7, 1, 6, 3, 2})
	f.Add([]byte{0xff, 0x40, 0x80, 0x09, 2, 4, 6, 2})
	f.Add([]byte{0x0e, 0x0f, 0x0d})       // Append, append from the peer, then read the peer's byte.
	f.Add([]byte{0x0e, 0x0f, 0x06, 0x0d}) // An empty append leaves the read position in place.
	// Reopen for reading, deny writes, read again, then close and retry I/O.
	f.Add([]byte{0x18, 0x2c, 0x0a, 0x08, 0x00, 0x0a, 0x0c, 0x02, 0x08, 0x0c, 0x6c, 0x0a})
	// Reopen for writing, deny reads around truncation, and append from a peer.
	f.Add([]byte{0x4c, 0x08, 0x0a, 0x04, 0x02, 0x08, 0x0f, 0x85, 0x0b})
	// Close an appender, retry I/O, then open a reader while its peer appends.
	f.Add([]byte{0x0e, 0x1c, 0x0e, 0x0d, 0x3c, 0x0d, 0x0e, 0x0f, 0x0d})
	f.Fuzz(func(t *testing.T, operations []byte) {
		v := gofs.NewMemory()
		defer func() {
			if err := v.Close(); err != nil {
				t.Error(err)
			}
		}()
		type stream struct {
			file   gofs.File
			opts   gofs.OpenOptions
			offset int
			closed bool
		}
		open := func(slot int, read, write bool) stream {
			opts := gofs.OpenOptions{Read: read, Write: write, Create: true, Coherent: true, Append: slot >= 2 && write}
			file, err := v.Open(ctx, filePath, opts)
			if err != nil || file == nil {
				t.Fatalf("open slot %d with %+v = (%v, %v)", slot, opts, file, err)
			}
			return stream{file: file, opts: opts}
		}
		closeStream := func(s *stream) {
			var want error
			if s.closed {
				want = gofs.ErrClosed
			}
			if err := s.file.Close(); err != want {
				t.Fatalf("Close = %v, want %v", err, want)
			}
			s.closed = true
		}
		handles := [...]stream{open(0, true, true), open(1, true, true), open(2, true, true), open(3, false, true)}
		defer func() {
			for _, s := range handles {
				if !s.closed {
					if err := s.file.Close(); err != nil {
						t.Error(err)
					}
				}
			}
		}()
		var content []byte
		for step, op := range operations[:min(len(operations), 256)] {
			index := int(op & 1)
			length := int(op >> 3)
			data := bytes.Repeat([]byte{op}, length)
			switch action := op & 7; action {
			case 0, 1, 6, 7:
				if action >= 6 {
					index += 2
				}
				s := &handles[index]
				before := bytes.Clone(data)
				n, err := s.file.Write(data)
				var want int
				var wantErr error
				switch {
				case s.closed:
					wantErr = gofs.ErrClosed
				case !s.opts.Write:
					wantErr = gofs.ErrPermission
				default:
					want = length
				}
				if n != want || err != wantErr || !bytes.Equal(data, before) {
					t.Fatalf("step %d: write on slot %d = (%d, %v, %x), want (%d, %v, %x)", step, index, n, err, data, want, wantErr, before)
				}
				if want > 0 {
					start := s.offset
					if s.opts.Append {
						start = len(content)
					}
					end := start + want
					for len(content) < end {
						content = append(content, 0)
					}
					copy(content[start:end], before)
					s.offset = end
				}
			case 2, 3, 5:
				if action == 5 {
					index = 2 + int(op>>7)
				}
				s := &handles[index]
				before := bytes.Clone(data)
				n, err := s.file.Read(data)
				var want int
				var wantErr error
				switch {
				case s.closed:
					wantErr = gofs.ErrClosed
				case !s.opts.Read:
					wantErr = gofs.ErrPermission
				case length > 0 && s.offset >= len(content):
					wantErr = io.EOF
				case s.offset < len(content):
					want = copy(before, content[s.offset:])
				}
				if n != want || err != wantErr || !bytes.Equal(data, before) {
					t.Fatalf("step %d: read on slot %d at %d = (%d, %v, %x), want (%d, %v, %x)", step, index, s.offset, n, err, data, want, wantErr, before)
				}
				s.offset += want
			case 4:
				if length != 0 {
					// Use the upper bits to select a slot and either close it
					// or reopen it with the selected read and write rights.
					slot := (length - 1) % len(handles)
					mode := ((length - 1) / len(handles)) % 4
					s := &handles[slot]
					if mode == 0 || !s.closed {
						closeStream(s)
					}
					if mode != 0 {
						*s = open(slot, mode&1 != 0, mode&2 != 0)
					}
					continue
				}
				trunc, err := v.Open(ctx, filePath, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
				if err != nil {
					t.Fatal(err)
				}
				if err = trunc.Close(); err != nil {
					t.Fatal(err)
				}
				content = nil
			}
			// Reuse the caller's scratch space. A retained slice would now
			// change file contents without another write.
			clear(data)
		}
		reader := openFile(t, v, gofs.OpenOptions{Read: true})
		got, err := io.ReadAll(reader)
		if err != nil || !bytes.Equal(got, content) {
			t.Errorf("final file = %x, %v, want %x", got, err, content)
		}
	})
}

func FuzzMemoryCreationMode(f *testing.F) {
	const (
		setMode uint8 = 1 << iota
		setOwner
		setGroup
		ownerOnly
		occupiedSlot
	)
	for _, mode := range []uint32{0, 0200, 0400, 0600, 0777, 01000} {
		f.Add(mode, setMode)
		f.Add(mode, setMode|ownerOnly)
		f.Add(mode, setMode|occupiedSlot)
	}
	f.Add(uint32(0400), uint8(0))
	f.Add(uint32(01000), occupiedSlot)
	for _, principals := range []uint8{setOwner, setGroup, setOwner | setGroup} {
		f.Add(uint32(0400), setMode|principals)
		f.Add(uint32(0400), setMode|principals|occupiedSlot)
	}
	f.Fuzz(func(t *testing.T, bits uint32, flags uint8) {
		v := gofs.NewMemory()
		defer func() {
			if err := v.Close(); err != nil {
				t.Error(err)
			}
		}()
		occupied := flags&occupiedSlot != 0
		const original = "old"
		if occupied {
			writeBytes(t, openFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte(original))
		}
		security := gofs.CreateSecurity{
			Perm:  gofs.OptionalMode{Set: flags&setMode != 0, Value: gofs.Mode(bits)},
			Owner: gofs.OptionalPrincipal{Set: flags&setOwner != 0, Value: gofs.PrincipalID{Authority: "local", Scheme: "uid", ID: "1"}},
			Group: gofs.OptionalPrincipal{Set: flags&setGroup != 0, Value: gofs.PrincipalID{Authority: "local", Scheme: "gid", ID: "2"}},
		}
		if flags&ownerOnly != 0 {
			security.Access = gofs.OwnerOnly
		}
		opts := gofs.OpenOptions{Read: true, Write: true, Create: true, Truncate: occupied, Security: security}
		var wantErr error
		switch {
		case security.Perm.Set && (bits > 0777 || flags&ownerOnly != 0 && bits&0077 != 0):
			wantErr = gofs.ErrInvalidOptions
		case !occupied && flags&(setOwner|setGroup) != 0:
			wantErr = gofs.ErrNotSupported
		}
		h, err := v.Open(ctx, filePath, opts)
		wantInfo := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true}
		if wantErr != nil {
			if h != nil || !errors.Is(err, wantErr) {
				t.Fatalf("Open with %+v = (%v, %v), want (nil, %v)", opts, h, err, wantErr)
			}
			checkClass(t, err, wantErr, gofs.EffectNone)
			if !occupied {
				if _, err := v.Lstat(ctx, filePath); !errors.Is(err, gofs.ErrNotExist) {
					t.Fatalf("Lstat after refused creation = %v, want ErrNotExist", err)
				}
				return
			}
			wantInfo.Size = int64(len(original))
			if info, err := v.Lstat(ctx, filePath); err != nil || info != wantInfo {
				t.Fatalf("Lstat after refused truncation = (%+v, %v), want (%+v, nil)", info, err, wantInfo)
			}
			reader := openFile(t, v, gofs.OpenOptions{Read: true})
			if data, err := io.ReadAll(reader); err != nil || string(data) != original {
				t.Fatalf("read after refused truncation = (%q, %v), want (%q, nil)", data, err, original)
			}
			return
		}
		if err != nil || h == nil {
			t.Fatalf("Open with %+v = (%v, %v), want a file", opts, h, err)
		}
		if n, err := h.Read([]byte{0xff}); n != 0 || err != io.EOF {
			t.Fatalf("read after creation or truncation = (%d, %v), want (0, EOF)", n, err)
		}
		writeBytes(t, h, []byte{0xa5})
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		wantInfo.Size = 1
		if !occupied && security.Perm.Set {
			wantInfo.Mode = gofs.Mode(bits)
		}
		if info, err := v.Lstat(ctx, filePath); err != nil || info != wantInfo {
			t.Fatalf("Lstat after successful open and write = (%+v, %v), want (%+v, nil)", info, err, wantInfo)
		}
		for _, access := range []struct {
			opts gofs.OpenOptions
			bit  gofs.Mode
		}{
			{gofs.OpenOptions{Read: true}, 0400},
			{gofs.OpenOptions{Write: true}, 0200},
		} {
			h, err := v.Open(ctx, filePath, access.opts)
			if wantInfo.Mode&access.bit == 0 {
				if h != nil || !errors.Is(err, gofs.ErrPermission) {
					t.Fatalf("reopen with %+v = (%v, %v), want (nil, ErrPermission)", access.opts, h, err)
				}
				checkClass(t, err, gofs.ErrPermission, gofs.EffectNone)
				continue
			}
			if err != nil || h == nil {
				t.Fatalf("reopen with %+v = (%v, %v), want a file", access.opts, h, err)
			}
			if access.opts.Read {
				if data, err := io.ReadAll(h); err != nil || !bytes.Equal(data, []byte{0xa5}) {
					t.Fatalf("read after reopening = (%x, %v), want (a5, nil)", data, err)
				}
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Vary the request context and lifetime independently. Cancellation wins only
// on a live receiver and remains observable after a fresh context is supplied
// to a failed cursor.
func FuzzMemoryLifetime(f *testing.F) {
	for _, closed := range []bool{true, false} {
		for i := uint8(0); i < 5; i++ {
			f.Add(closed, i, "canceled by test")
		}
	}
	f.Fuzz(func(t *testing.T, closed bool, contextKind uint8, reason string) {
		v := gofs.NewMemory()
		dir, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		c := ctx
		var want, cause error
		switch contextKind % 5 {
		case 0:
			c = nil
			want = gofs.ErrInvalidOptions
		case 1:
			c = (*pointerContext)(nil)
			want = gofs.ErrInvalidOptions
		case 2:
			var stop context.CancelFunc
			c, stop = context.WithCancel(ctx)
			stop()
			cause = context.Canceled
		case 3:
			var stop context.CancelCauseFunc
			c, stop = context.WithCancelCause(ctx)
			cause = errors.New(reason)
			stop(cause)
		}
		if closed {
			if err = v.Close(); err != nil {
				t.Fatal(err)
			}
			if err = v.Close(); err != gofs.ErrClosed {
				t.Fatal(err)
			}
			if err = dir.Close(); err != nil {
				t.Fatal(err)
			}
			if want == nil {
				want = gofs.ErrClosed
			}
		}
		expected := want
		if expected == nil {
			expected = cause
		}
		opts := gofs.OpenOptions{Read: true, Create: true, Security: gofs.CreateSecurity{
			Owner: gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id", ID: "0"}},
		}}
		h, err := v.Open(c, filePath, opts)
		if expected == nil {
			expected = gofs.ErrNotSupported
		}
		if h != nil || !errors.Is(err, expected) {
			t.Fatal(h, err, expected)
		}
		entries, err := dir.ReadDir(c, 1)
		switch {
		case want != nil:
			if err != want {
				t.Fatal(err, want)
			}
		case cause != nil:
			if !errors.Is(err, cause) || !errors.Is(err, context.Canceled) {
				t.Fatal(err, cause)
			}
			if _, again := dir.ReadDir(ctx, 1); again != err {
				t.Fatal(again, err)
			}
		default:
			if err != io.EOF {
				t.Fatal(err)
			}
		}
		if len(entries) != 0 {
			t.Fatal(entries)
		}
	})
}

func TestMemoryConcurrentAppend(t *testing.T) {
	v := gofs.NewMemory()
	opts := gofs.OpenOptions{Write: true, Create: true, Append: true}
	const writers = 16
	start := make(chan struct{})
	var group sync.WaitGroup
	for i := 0; i < writers; i++ {
		h := openFile(t, v, opts)
		group.Add(1)
		go func(tag byte) {
			defer group.Done()
			<-start
			block := bytes.Repeat([]byte{tag}, 32)
			for j := 0; j < 8; j++ {
				if n, err := h.Write(block); err != nil || n != len(block) {
					t.Errorf("append = %d, %v", n, err)
					return
				}
			}
		}(byte(i))
	}
	close(start)
	// Metadata readers sample the file while its slice header is growing.
	// Each stat and snapshot must see a size from a complete append.
	for i := 0; i < writers*8; i++ {
		info, err := v.Lstat(ctx, filePath)
		if err != nil || !info.SizeKnown || info.Size < 0 || info.Size > writers*8*32 || info.Size%32 != 0 {
			t.Error("stat during append", info, err)
			break
		}
		d, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Error("open directory during append", err)
			break
		}
		entries, err := d.ReadDir(ctx, 1)
		if err != nil || len(entries) != 1 || !entries[0].Info.SizeKnown ||
			entries[0].Info.Size < info.Size || entries[0].Info.Size > writers*8*32 || entries[0].Info.Size%32 != 0 {
			t.Error("snapshot during append", entries, err)
		}
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}
	group.Wait()
	reader := openFile(t, v, gofs.OpenOptions{Read: true})
	content, err := io.ReadAll(reader)
	if err != nil || len(content) != writers*8*32 {
		t.Fatal(len(content), err)
	}
	var seen [writers]int
	for len(content) > 0 {
		tag := content[0]
		if int(tag) >= writers || !bytes.Equal(content[:32], bytes.Repeat([]byte{tag}, 32)) {
			t.Fatal("interleaved append", content[:32])
		}
		seen[tag]++
		content = content[32:]
	}
	for i, count := range seen {
		if count != 8 {
			t.Fatalf("writer %d contributed %d blocks", i, count)
		}
	}
}

func TestMemoryConcurrentReadAndResize(t *testing.T) {
	v := gofs.NewMemory()
	t.Cleanup(func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	})
	writer := openFile(t, v, gofs.OpenOptions{Write: true, Create: true, Append: true, Coherent: true})
	reader := openFile(t, v, gofs.OpenOptions{Read: true, Coherent: true})
	writeBytes(t, writer, []byte("x"))
	var first [1]byte
	if n, err := reader.Read(first[:]); n != 1 || err != nil || first[0] != 'x' {
		t.Fatalf("first read = (%d, %v, %q), want (1, nil, x)", n, err, first)
	}

	const iterations = 256
	start := make(chan struct{})
	var reads sync.WaitGroup
	reads.Add(1)
	go func() {
		defer reads.Done()
		<-start
		// During resizing the file holds at most one byte. The reader
		// stays at offset one and every EOF leaves its buffer unchanged.
		buf := [1]byte{0xff}
		for range iterations {
			if n, err := reader.Read(buf[:]); n != 0 || err != io.EOF || buf[0] != 0xff {
				t.Errorf("read during resize = (%d, %v, %x), want (0, EOF, ff)", n, err, buf)
				return
			}
		}
	}()
	close(start)
	defer reads.Wait()
	for range iterations {
		trunc, err := v.Open(ctx, filePath, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := trunc.Close(); err != nil {
			t.Fatal(err)
		}
		writeBytes(t, writer, []byte("x"))
	}
	reads.Wait()

	writeBytes(t, writer, []byte("y"))
	if data, err := io.ReadAll(reader); err != nil || string(data) != "y" {
		t.Fatalf("read after append = (%q, %v), want (y, nil)", data, err)
	}
}

func TestMemoryConcurrentSnapshots(t *testing.T) {
	v := gofs.NewMemory()
	opts := gofs.OpenOptions{Write: true, Create: true, Append: true}
	a, err := v.Open(ctx, gofs.MustPath("/a"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := v.Open(ctx, gofs.MustPath("/b"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	var scans sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		scans.Add(1)
		go func() {
			defer scans.Done()
			<-start
			for j := 0; j < 256; j++ {
				d, err := v.OpenDir(ctx, gofs.Root())
				if err != nil {
					t.Error(err)
					return
				}
				entries, err := d.ReadDir(ctx, 2)
				closeErr := d.Close()
				// The writer grows /a first in every iteration. At any
				// single instant, /a leads /b by at most one byte.
				if err != nil || closeErr != nil || len(entries) != 2 ||
					entries[0].Info.Size < entries[1].Info.Size ||
					entries[0].Info.Size-entries[1].Info.Size > 1 {
					t.Error("inconsistent snapshot", entries, err, closeErr)
					return
				}
			}
		}()
	}
	close(start)
	defer scans.Wait()
	for i := 0; i < 256; i++ {
		writeBytes(t, a, []byte{1})
		writeBytes(t, b, []byte{1})
	}
}

func TestMemoryOpeningContext(t *testing.T) {
	c, stop := context.WithCancel(ctx)
	defer stop()
	v := gofs.NewMemory()
	f, err := v.Open(c, filePath, gofs.OpenOptions{Write: true, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	d, err := v.OpenDir(c, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	second, err := v.OpenDir(c, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	child, err := v.Sub(c, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if err = v.Close(); err != nil {
		t.Fatal(err)
	}
	writeBytes(t, f, []byte("live"))
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	meta, err := child.Lstat(ctx, filePath)
	if err != nil || meta.Size != 4 {
		t.Fatal(meta, err)
	}
	batch, err := d.ReadDir(ctx, 1)
	if err != nil || len(batch) != 1 || batch[0].Info.Size != 0 {
		t.Fatal(batch, err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	batch[0] = gofs.Entry{}
	other, err := second.ReadDir(ctx, 1)
	if err != nil || len(other) != 1 || other[0].Name.String() != "file" || other[0].Info.Size != 0 {
		t.Fatalf("second cursor after reading, closing and editing the first batch = %v, %v", other, err)
	}
	if err = second.Close(); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
}
