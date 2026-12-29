package mem_test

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
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

var ctx = context.Background()

func TestMemoryIndependentTrees(t *testing.T) {
	first, second := mem.NewMemory(), mem.NewMemory()
	testfs.OwnHandle(t, first)
	testfs.OwnHandle(t, second)
	testfs.WriteBytes(t, testfs.OpenFile(t, first, gofs.OpenOptions{Create: true, Write: true}), []byte("first"))
	if info, err := second.Lstat(ctx, testfs.FilePath); err != gofs.ErrNotExist || info != (gofs.Info{}) {
		t.Fatalf("second tree observed the first tree's file: %+v, %v", info, err)
	}
}

func TestMemoryAcquisitionRaces(t *testing.T) {
	const workers = 32
	for _, raceClose := range []bool{false, true} {
		v := mem.NewMemory()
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
				f, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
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
			testfs.WriteBytes(t, f, []byte("reserved"))
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		info, err := child.Lstat(ctx, testfs.FilePath)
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
			v := mem.NewMemory()
			testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte("data"))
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
					if info, err := h.Lstat(ctx, testfs.FilePath); err != nil || info != want {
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
	v := mem.NewMemory()
	names := make(map[gofs.Name]bool)
	var want []gofs.Entry
	info := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true}
	for _, spelling := range spellings {
		name, err := gofs.ParseName(spelling)
		if err != nil || names[name] {
			continue
		}
		names[name] = true
		info.Size = int64(len(names))
		want = append(want, gofs.Entry{Name: name, Info: info})
		path, err := gofs.Root().Child(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := v.Open(ctx, path, gofs.OpenOptions{Create: true, Write: true})
		if err != nil {
			t.Fatal(err)
		}
		testfs.WriteBytes(t, f, make([]byte, info.Size))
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
	// A second scan may reuse the name order, but must sample new sizes.
	after, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := after.ReadDir(ctx, 0)
	if err != nil || len(entries) != len(want) {
		t.Fatalf("after truncation: %v, %v", entries, err)
	}
	if err := after.Close(); err != nil {
		t.Fatal(err)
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
	for i, entry := range entries {
		expected := want[i]
		expected.Info.Size = 0
		if entry != expected {
			t.Fatalf("after truncation entry %d = %+v, want %+v", i, entry, expected)
		}
	}
	return d, want
}

func TestMemoryDirectoryReadRemaining(t *testing.T) {
	for _, limit := range []int{0, -1, math.MinInt} {
		d, want := openMemoryDirectorySnapshot(t, []string{"b", "a", "c"})
		first, err := d.ReadDir(ctx, 1)
		if err != nil || !slices.Equal(first, want[:1]) {
			t.Fatal(first, err)
		}
		got, err := d.ReadDir(ctx, limit)
		if err != nil || !slices.Equal(got, want[1:]) {
			t.Fatalf("ReadDir(%d) = %v, %v", limit, got, err)
		}
		if b, err := d.ReadDir(ctx, limit); b == nil || len(b) != 0 || err != nil {
			t.Fatal(b, err)
		}
		if b, err := d.ReadDir(ctx, 1); len(b) != 0 || err != io.EOF {
			t.Fatal(b, err)
		}
		if err := d.Close(); err != nil || !slices.Equal(first, want[:1]) || !slices.Equal(got, want[1:]) {
			t.Fatal(first, got, err)
		}
		if b, err := d.ReadDir(ctx, limit); len(b) != 0 || err != gofs.ErrClosed {
			t.Fatal(b, err)
		}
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
	var typedNil *testfs.PointerContext
	contexts := [...]context.Context{ctx, nil, typedNil, canceled}
	var terminal error
	var offset int
	var batches [][]gofs.Entry
	read := func(c context.Context, limit int) {
		t.Helper()
		entries, err := d.ReadDir(c, limit)
		var wantErr error
		switch {
		case c == nil || c == typedNil:
			wantErr = gofs.ErrInvalidOptions
		case closed:
			wantErr = gofs.ErrClosed
		case terminal != nil:
			if limit > 0 {
				wantErr = terminal
			}
		case c == canceled:
			if len(entries) != 0 || !errors.Is(err, context.Canceled) || !errors.Is(err, why) {
				t.Fatalf("canceled ReadDir(%d) = (%+v, %v), want no entries and cancellation with cause", limit, entries, err)
			}
			testfs.CheckClass(t, err, nil, gofs.EffectNone)
			return
		case limit <= 0:
			if err != nil || !slices.Equal(entries, want[offset:]) {
				t.Fatalf("ReadDir(%d) = %v, %v, want %v", limit, entries, err, want[offset:])
			}
			batches = append(batches, entries)
			offset, terminal = len(want), io.EOF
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

	read(nil, 0)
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
	// Exercise the transition from the inline snapshot to cached order.
	for _, count := range []int{16, 17, 32} {
		names := make([]byte, 0, 2*count)
		for i := count; i > 0; i-- {
			names = append(names, byte('A'+i), 0)
		}
		f.Add(names, uint8(3), []byte{0, 2, 3, 1})
	}
	// Read a batch, reject invalid arguments, cancel, then resume.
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
			v := mem.NewMemory()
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
				r.file, r.openErr = v.Open(c, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true})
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
			if _, err := sibling.Lstat(ctx, testfs.FilePath); err != gofs.ErrNotExist {
				t.Fatal(err)
			}
			if err := sibling.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMemoryContextAndLifetime(t *testing.T) {
	v := mem.NewMemory()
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
	var typedNil *testfs.PointerContext
	for _, bad := range []context.Context{nil, typedNil} {
		if f, err := v.Open(bad, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true}); f != nil || err != gofs.ErrInvalidOptions {
			t.Fatal(f, err)
		}
		if entries, err := d.ReadDir(bad, 1); entries != nil || err != gofs.ErrInvalidOptions {
			t.Fatal(entries, err)
		}
	}
	why := errors.New("stop")
	canceled, cancel := context.WithCancelCause(ctx)
	cancel(why)
	f, err := v.Open(canceled, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true})
	if f != nil || !errors.Is(err, why) || !errors.Is(err, context.Canceled) {
		t.Fatal(f, err)
	}
	testfs.CheckClass(t, err, nil, gofs.EffectNone)
	if _, err = v.Lstat(ctx, testfs.FilePath); err != gofs.ErrNotExist {
		t.Fatal(err)
	}
	first, err := d.ReadDir(ctx, 1)
	if err != nil || len(first) != 1 || first[0].Name.String() != "a" {
		t.Fatal(first, err)
	}
	entries, cancelErr := d.ReadDir(canceled, 1)
	if len(entries) != 0 || !errors.Is(cancelErr, why) || !errors.Is(cancelErr, context.Canceled) {
		t.Fatal(entries, cancelErr)
	}
	testfs.CheckClass(t, cancelErr, nil, gofs.EffectNone)
	if entries, err = d.ReadDir(ctx, 0); err != nil || len(entries) != 1 || entries[0].Name.String() != "b" {
		t.Fatal(entries, err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	if first[0].Name.String() != "a" {
		t.Fatal("closing the resumed cursor changed an earlier batch", first)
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
	if f, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{}); f != nil || err != gofs.ErrClosed {
		t.Fatal(f, err)
	}
}

func TestMemoryDeadlineCause(t *testing.T) {
	v := mem.NewMemory()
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
		testfs.CheckClass(t, err, nil, gofs.EffectNone)
	}
	if f, err := v.Open(expired, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true}); f != nil {
		t.Fatalf("expired Open returned %v, %v", f, err)
	} else {
		checkDeadline(err)
	}
	if _, err := v.Lstat(ctx, testfs.FilePath); err != gofs.ErrNotExist {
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
	if entries, err = d.ReadDir(ctx, 1); len(entries) != 0 || err != io.EOF {
		t.Fatalf("ReadDir after expired read = %v, %v", entries, err)
	}
}

func TestMemorySecurity(t *testing.T) {
	principal := gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{Authority: "test", Scheme: "id", ID: "1"}}
	v := mem.NewMemory()
	opts := gofs.OpenOptions{Read: true, Create: true, Security: gofs.CreateSecurity{Group: principal}}
	if f, err := v.Open(ctx, testfs.FilePath, opts); f != nil || err != gofs.ErrNotSupported {
		t.Fatal(f, err)
	}
	if _, err := v.Lstat(ctx, testfs.FilePath); err != gofs.ErrNotExist {
		t.Fatal(err)
	}
	mode := gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.WithMode(0400)}
	creator := opts
	creator.Write = true
	creator.Security = mode
	testfs.WriteBytes(t, testfs.OpenFile(t, v, creator), []byte("keep me"))
	opts.Security = gofs.CreateSecurity{Owner: principal}
	reader := testfs.OpenFile(t, v, opts)
	info, err := v.Lstat(ctx, testfs.FilePath)
	if err != nil || info.Mode != 0400 || !info.ModeKnown || info.Owner.Set || info.Group.Set {
		t.Fatal(info, err)
	}
	if f, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Write: true, Truncate: true}); f != nil || err != gofs.ErrPermission {
		t.Fatal(f, err)
	}
	if got, err := io.ReadAll(reader); err != nil || string(got) != "keep me" {
		t.Fatalf("file after denied truncation = %q, %v", got, err)
	}
}

func TestMemoryIgnoresUnsetCreationFields(t *testing.T) {
	v := mem.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
	policy := gofs.CreateSecurity{
		Perm:  gofs.OptionalMode{Value: 0400},
		Owner: gofs.OptionalPrincipal{Value: gofs.PrincipalID{Authority: "local", Scheme: "uid", ID: "1"}},
		Group: gofs.OptionalPrincipal{Value: gofs.PrincipalID{Authority: "local", Scheme: "gid", ID: "2"}},
	}
	testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true, Security: policy})
	testfs.OpenFile(t, v, gofs.OpenOptions{Security: policy})
	want := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true}
	if got, err := v.Lstat(ctx, testfs.FilePath); err != nil || got != want {
		t.Fatalf("Lstat after creation = (%+v, %v), want (%+v, nil)", got, err, want)
	}
}

func TestMemoryTruncatePreservesCreationMode(t *testing.T) {
	v := mem.NewMemory()
	defer func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	}()
	testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true, Coherent: true,
		Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: 0640}},
	}), []byte("original"))
	reader := testfs.OpenFile(t, v, gofs.OpenOptions{Read: true, Coherent: true})
	testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true, Truncate: true, Coherent: true,
		Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: 0400}},
	})
	want := gofs.Info{Kind: gofs.KindFile, Mode: 0640, ModeKnown: true, SizeKnown: true}
	if got, err := v.Lstat(ctx, testfs.FilePath); err != nil || got != want {
		t.Fatalf("Lstat after truncation = (%+v, %v), want (%+v, nil)", got, err, want)
	}
	if data, err := io.ReadAll(reader); err != nil || len(data) != 0 {
		t.Fatalf("read after truncation = (%q, %v), want empty contents", data, err)
	}
}

func TestMemoryCombinedOpenPermissions(t *testing.T) {
	for _, mode := range []gofs.Mode{0200, 0400} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			v := mem.NewMemory()
			t.Cleanup(func() {
				if err := v.Close(); err != nil {
					t.Error(err)
				}
			})
			// The creating handle supplies the direction that subsequent opens
			// cannot obtain. A second handle supplies the permitted direction.
			createReader := mode == 0200
			creator := testfs.OpenFile(t, v, gofs.OpenOptions{
				Read: createReader, Write: !createReader, Create: true,
				Security: gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: mode}},
			})
			reader, writer := creator, creator
			if createReader {
				writer = testfs.OpenFile(t, v, gofs.OpenOptions{Write: true})
			} else {
				reader = testfs.OpenFile(t, v, gofs.OpenOptions{Read: true})
			}
			testfs.WriteBytes(t, writer, []byte("original"))
			before, err := v.Lstat(ctx, testfs.FilePath)
			if err != nil {
				t.Fatal(err)
			}

			file, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Read: true, Write: true, Truncate: true})
			if file != nil {
				if closeErr := file.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				t.Fatalf("combined open returned a file and %v, want nil and ErrPermission", err)
			}
			if !errors.Is(err, gofs.ErrPermission) {
				t.Fatalf("combined open = %v, want ErrPermission", err)
			}
			testfs.CheckClass(t, err, gofs.ErrPermission, gofs.EffectNone)
			after, err := v.Lstat(ctx, testfs.FilePath)
			if err != nil || after != before {
				t.Fatalf("Lstat after refusal = (%+v, %v), want %+v", after, err, before)
			}
			if data, err := io.ReadAll(reader); err != nil || string(data) != "original" {
				t.Fatalf("read after refusal = (%q, %v), want (original, nil)", data, err)
			}
		})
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
			v := mem.NewMemory()
			writer := testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true})
			testfs.WriteBytes(t, writer, []byte("original"))
			before, err := v.Lstat(ctx, testfs.FilePath)
			if err != nil {
				t.Fatal(err)
			}
			opts := gofs.OpenOptions{Write: true, Truncate: true, Create: tc.create, Security: tc.policy}
			f, err := v.Open(ctx, testfs.FilePath, opts)
			if f != nil || !errors.Is(err, gofs.ErrInvalidOptions) {
				t.Fatalf("Open = (%v, %v), want nil and ErrInvalidOptions", f, err)
			}
			testfs.CheckClass(t, err, gofs.ErrInvalidOptions, gofs.EffectNone)
			after, err := v.Lstat(ctx, testfs.FilePath)
			if err != nil || after != before {
				t.Fatalf("Lstat after refusal = (%+v, %v), want %+v", after, err, before)
			}
			reader := testfs.OpenFile(t, v, gofs.OpenOptions{Read: true})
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
	wide := slices.Clone(reversed)
	for i := 31; i >= 0; i-- {
		wide = append(wide, fmt.Sprintf("file-%d", i))
	}
	// Exercise both sides of the inline snapshot allocation boundary.
	for _, count := range []int{15, 16, 17, len(wide)} {
		checkDirOrder(t, wide[:count], 3, nil)
	}
}

func TestMemoryRepeatedSnapshots(t *testing.T) {
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	peer, err := v.Sub(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	testfs.OwnHandle(t, peer)

	// Exercise the large-directory path, including names outside UTF-8.
	var want []gofs.Entry
	add := func(name string) {
		f, err := peer.Open(ctx, gofs.MustPath("/"+name), gofs.OpenOptions{Create: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		want = append(want, gofs.Entry{Name: gofs.MustName(name), Info: gofs.Info{
			Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true,
		}})
	}
	for i := range 64 {
		add(fmt.Sprintf("file-%02d", i))
	}
	scan := func() []gofs.Entry {
		d, err := v.OpenDir(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		defer testfs.OwnHandle(t, d)()
		got, err := d.ReadDir(ctx, 0)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("snapshot = %v, %v, want %v", got, err, want)
		}
		return got
	}
	scan()[0] = gofs.Entry{}
	before := scan()
	writer, err := peer.Open(ctx, gofs.MustPath("/file-13"), gofs.OpenOptions{Write: true})
	if err != nil {
		t.Fatal(err)
	}
	testfs.OwnHandle(t, writer)
	testfs.WriteBytes(t, writer, []byte("updated"))
	want[13].Info.Size = 7
	scan()
	add("\xff")
	scan()
	scan()
	if before[13].Info.Size != 0 || len(before) != 64 {
		t.Fatal("later scans changed a returned snapshot")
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
		v := mem.NewMemory()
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
			file, err := v.Open(ctx, testfs.FilePath, opts)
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
				trunc, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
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
		reader := testfs.OpenFile(t, v, gofs.OpenOptions{Read: true})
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
	for _, mode := range []uint32{0, 0001, 0077, 0200, 0400, 0600, 0777, 01000} {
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
		v := mem.NewMemory()
		defer func() {
			if err := v.Close(); err != nil {
				t.Error(err)
			}
		}()
		occupied := flags&occupiedSlot != 0
		const original = "old"
		if occupied {
			testfs.WriteBytes(t, testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true}), []byte(original))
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
		h, err := v.Open(ctx, testfs.FilePath, opts)
		wantInfo := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, SizeKnown: true}
		if wantErr != nil {
			if h != nil || !errors.Is(err, wantErr) {
				t.Fatalf("Open with %+v = (%v, %v), want (nil, %v)", opts, h, err, wantErr)
			}
			testfs.CheckClass(t, err, wantErr, gofs.EffectNone)
			if !occupied {
				if _, err := v.Lstat(ctx, testfs.FilePath); !errors.Is(err, gofs.ErrNotExist) {
					t.Fatalf("Lstat after refused creation = %v, want ErrNotExist", err)
				}
				return
			}
			wantInfo.Size = int64(len(original))
			if info, err := v.Lstat(ctx, testfs.FilePath); err != nil || info != wantInfo {
				t.Fatalf("Lstat after refused truncation = (%+v, %v), want (%+v, nil)", info, err, wantInfo)
			}
			reader := testfs.OpenFile(t, v, gofs.OpenOptions{Read: true})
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
		testfs.WriteBytes(t, h, []byte{0xa5})
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		wantInfo.Size = 1
		if !occupied && security.Perm.Set {
			wantInfo.Mode = gofs.Mode(bits)
		}
		if info, err := v.Lstat(ctx, testfs.FilePath); err != nil || info != wantInfo {
			t.Fatalf("Lstat after successful open and write = (%+v, %v), want (%+v, nil)", info, err, wantInfo)
		}
		for _, access := range []struct {
			opts gofs.OpenOptions
			bit  gofs.Mode
		}{
			{gofs.OpenOptions{}, 0400},
			{gofs.OpenOptions{Create: true}, 0400},
			{gofs.OpenOptions{Read: true}, 0400},
			{gofs.OpenOptions{Write: true}, 0200},
		} {
			h, err := v.Open(ctx, testfs.FilePath, access.opts)
			if wantInfo.Mode&access.bit == 0 {
				if h != nil || !errors.Is(err, gofs.ErrPermission) {
					t.Fatalf("reopen with %+v = (%v, %v), want (nil, ErrPermission)", access.opts, h, err)
				}
				testfs.CheckClass(t, err, gofs.ErrPermission, gofs.EffectNone)
				continue
			}
			if err != nil || h == nil {
				t.Fatalf("reopen with %+v = (%v, %v), want a file", access.opts, h, err)
			}
			if access.bit == 0400 {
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
// on a live receiver. A fresh context can resume a canceled read.
func FuzzMemoryLifetime(f *testing.F) {
	for _, closed := range []bool{true, false} {
		for i := uint8(0); i < 5; i++ {
			f.Add(closed, i, "canceled by test")
		}
	}
	f.Fuzz(func(t *testing.T, closed bool, contextKind uint8, reason string) {
		v := mem.NewMemory()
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
			c = (*testfs.PointerContext)(nil)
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
		h, err := v.Open(c, testfs.FilePath, opts)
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
			if _, again := dir.ReadDir(ctx, 1); again != io.EOF {
				t.Fatal(again)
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

func TestMemoryChunkedGrowth(t *testing.T) {
	v := mem.NewMemory()
	testfs.OwnHandle(t, v)
	writer := testfs.OpenFile(t, v, gofs.OpenOptions{Create: true, Write: true})
	reader := testfs.OpenFile(t, v, gofs.OpenOptions{})
	// Cross both growth boundaries with unaligned chunks, reusing the
	// caller's buffer and checking the complete prefix after growth.
	chunk := make([]byte, 32767)
	var want []byte
	for i := 1; len(want) <= 1<<20; i++ {
		for j := range chunk {
			chunk[j] = byte(i + j)
		}
		testfs.WriteBytes(t, writer, chunk)
		want = append(want, chunk...)
	}
	clear(chunk)
	testfs.CheckRemaining(t, reader, string(want))

	testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Truncate: true})
	testfs.WriteBytes(t, writer, []byte("tail"))
	clear(want)
	testfs.CheckRemaining(t, testfs.OpenFile(t, v, gofs.OpenOptions{}), string(want)+"tail")
}

func TestMemoryConcurrentReadAndResize(t *testing.T) {
	v := mem.NewMemory()
	t.Cleanup(func() {
		if err := v.Close(); err != nil {
			t.Error(err)
		}
	})
	writer := testfs.OpenFile(t, v, gofs.OpenOptions{Write: true, Create: true, Append: true, Coherent: true})
	reader := testfs.OpenFile(t, v, gofs.OpenOptions{Read: true, Coherent: true})
	testfs.WriteBytes(t, writer, []byte("x"))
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
		trunc, err := v.Open(ctx, testfs.FilePath, gofs.OpenOptions{Write: true, Truncate: true, Coherent: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := trunc.Close(); err != nil {
			t.Fatal(err)
		}
		testfs.WriteBytes(t, writer, []byte("x"))
	}
	reads.Wait()

	testfs.WriteBytes(t, writer, []byte("y"))
	if data, err := io.ReadAll(reader); err != nil || string(data) != "y" {
		t.Fatalf("read after append = (%q, %v), want (y, nil)", data, err)
	}
}

func TestMemoryConcurrentSnapshots(t *testing.T) {
	v := mem.NewMemory()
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
		// Cross the inline snapshot boundary and invalidate larger name
		// orders while other goroutines scan. Keep /a and /b first.
		if i%4 == 0 {
			f, err := v.Open(ctx, gofs.MustPath(fmt.Sprintf("/z%d", i)), opts)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		}
		testfs.WriteBytes(t, a, []byte{1})
		testfs.WriteBytes(t, b, []byte{1})
	}
}

func TestMemoryOpeningContext(t *testing.T) {
	c, stop := context.WithCancel(ctx)
	defer stop()
	v := mem.NewMemory()
	f, err := v.Open(c, testfs.FilePath, gofs.OpenOptions{Write: true, Create: true})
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
	testfs.WriteBytes(t, f, []byte("live"))
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	meta, err := child.Lstat(ctx, testfs.FilePath)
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
