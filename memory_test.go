package gofs_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

func checkDirOrder(t *testing.T, spellings []string, batch int) {
	t.Helper()
	v := gofs.NewMemory()
	names := make(map[gofs.Name]bool)
	var want []string
	for _, spelling := range spellings {
		name, err := gofs.ParseName(spelling)
		if err != nil || names[name] {
			continue
		}
		names[name] = true
		want = append(want, spelling)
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
	for _, spelling := range want {
		path := gofs.MustPath("/" + spelling)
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
	if entries, err := d.ReadDir(ctx, 0); entries != nil || err != gofs.ErrInvalidOptions {
		t.Fatal(entries, err)
	}
	var batches [][]gofs.Entry
	var got []string
	slices.Sort(want)
	remaining := len(want)
	for {
		entries, err := d.ReadDir(ctx, batch)
		if err == io.EOF && len(entries) == 0 {
			break
		}
		if err != nil || len(entries) == 0 || len(entries) > batch {
			t.Fatal(entries, err)
		}
		if len(entries) > remaining {
			t.Fatalf("ReadDir returned %d entries with only %d remaining in the snapshot", len(entries), remaining)
		}
		remaining -= len(entries)
		batches = append(batches, entries)
		grown := append(entries, gofs.Entry{})
		grown[len(entries)].Name = gofs.MustName("replacement")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if entries, err := d.ReadDir(canceled, 1); len(entries) != 0 || err != io.EOF {
		t.Fatalf("ReadDir after EOF with canceled context = (%v, %v), want no entries and EOF", entries, err)
	}
	if entries, err := d.ReadDir(ctx, 1); len(entries) != 0 || err != io.EOF {
		t.Fatalf("ReadDir after EOF with live context = (%v, %v), want no entries and EOF", entries, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	// The caller still owns every earlier batch after later reads and close.
	for _, entries := range batches {
		for _, e := range entries {
			if e.Info != (gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, Size: 1, SizeKnown: true}) {
				t.Fatal(e)
			}
			got = append(got, e.Name.String())
		}
	}
	if !slices.Equal(want, got) {
		t.Fatalf("got %q want %q", got, want)
	}
	if _, err := d.ReadDir(ctx, 1); err != gofs.ErrClosed {
		t.Fatal(err)
	}
	if err := d.Close(); err != gofs.ErrClosed {
		t.Fatal(err)
	}
}

func FuzzMemoryDirectory(f *testing.F) {
	f.Add([]byte{}, uint8(0))
	f.Add([]byte("b\x00\xff\x00a\x00//."), uint8(0))
	f.Add([]byte("a\x00a\xff\x00b\x00é\x00e\u0301"), uint8(10))
	f.Fuzz(func(t *testing.T, names []byte, limit uint8) {
		if len(names) > 512 {
			names = names[:512]
		}
		checkDirOrder(t, strings.Split(string(names), "\x00"), int(limit)+1)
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
			checkDirOrder(t, order, limit)
		}
	}
	var wide []string
	for i := 31; i >= 0; i-- {
		wide = append(wide, fmt.Sprintf("file-%d", i))
	}
	checkDirOrder(t, wide, 3)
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

// Replay the same operations against two independent cursors and a byte-slice
// oracle. Each byte selects a handle and an operation. Comparing every read
// exposes accidental cursor sharing as well as stale reads past truncation.
func FuzzMemoryStreams(f *testing.F) {
	f.Add([]byte{0x18}) // A write that survives until the final read.
	f.Add([]byte{0, 1, 2, 3, 4, 5, 7, 1, 6, 3, 2})
	f.Add([]byte{0xff, 0x40, 0x80, 0x09, 2, 4, 6, 2})
	f.Fuzz(func(t *testing.T, operations []byte) {
		v := gofs.NewMemory()
		opts := gofs.OpenOptions{Read: true, Write: true, Create: true, Coherent: true}
		first := openFile(t, v, opts)
		second := openFile(t, v, opts)
		opts.Append = true
		appender := openFile(t, v, opts)
		handles := [2]gofs.File{first, second}
		var offsets [2]int
		var content []byte
		if len(operations) > 256 {
			operations = operations[:256]
		}
		for _, op := range operations {
			index := int(op & 1)
			offset := offsets[index]
			length := int(op >> 3)
			data := bytes.Repeat([]byte{op}, length)
			switch (op >> 1) & 3 {
			case 0:
				writeBytes(t, handles[index], data)
				if length > 0 {
					for len(content) < offset+length {
						content = append(content, 0)
					}
					copy(content[offset:], data)
					offsets[index] += length
				}
			case 1:
				before := bytes.Clone(data)
				n, err := handles[index].Read(data)
				available := content[min(offset, len(content)):]
				want := copy(before, available)
				var wantErr error
				if want == 0 && length != 0 {
					wantErr = io.EOF
				}
				if n != want || err != wantErr || !bytes.Equal(data, before) {
					t.Fatalf("read at %d: (%d,%v,%x), want (%d,%v,%x)", offset, n, err, data, want, wantErr, before)
				}
				offsets[index] += want
			case 2:
				trunc, err := v.Open(ctx, filePath, gofs.OpenOptions{Write: true, Truncate: true})
				if err != nil {
					t.Fatal(err)
				}
				if err = trunc.Close(); err != nil {
					t.Fatal(err)
				}
				content = nil
			case 3:
				writeBytes(t, appender, data)
				content = append(content, data...)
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
	for _, mode := range []uint32{0, 0200, 0400, 0600, 0777, 01000} {
		f.Add(mode, true)
		f.Add(mode, false)
	}
	f.Fuzz(func(t *testing.T, bits uint32, ownerOnly bool) {
		v := gofs.NewMemory()
		security := gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: gofs.Mode(bits)}}
		if ownerOnly {
			security.Access = gofs.OwnerOnly
		}
		opts := gofs.OpenOptions{Read: true, Create: true, Security: security}
		h, err := v.Open(ctx, filePath, opts)
		if bits > 0777 || ownerOnly && bits&0077 != 0 {
			if h != nil || err != gofs.ErrInvalidOptions {
				t.Fatal(h, err)
			}
			if _, err := v.Lstat(ctx, filePath); err != gofs.ErrNotExist {
				t.Fatalf("Lstat after refused creation = %v, want ErrNotExist", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = h.Close(); err != nil {
			t.Fatal(err)
		}
		meta, err := v.Lstat(ctx, filePath)
		if err != nil || !meta.ModeKnown || meta.Mode != gofs.Mode(bits) {
			t.Fatal(meta, err)
		}
		for _, write := range []bool{false, true} {
			h, err := v.Open(ctx, filePath, gofs.OpenOptions{Read: !write, Write: write})
			if write && bits&0200 == 0 || !write && bits&0400 == 0 {
				if h != nil || err != gofs.ErrPermission {
					t.Fatal(h, err)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if err = h.Close(); err != nil {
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
