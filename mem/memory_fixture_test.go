package mem

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

func TestMemoryCancelBeforeLockedOpen(t *testing.T) {
	for _, tt := range []struct {
		name, path string
		opts       gofs.OpenOptions
	}{
		{"create", "/new", gofs.OpenOptions{Write: true, Create: true}},
		{"truncate", "/dir/inner", gofs.OpenOptions{Write: true, Truncate: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			v := memoryFixture()
			path := gofs.MustPath(tt.path)
			before, beforeErr := v.Lstat(context.Background(), path)
			if tt.opts.Create && beforeErr != gofs.ErrNotExist || tt.opts.Truncate && (beforeErr != nil || before.Size == 0) {
				t.Fatalf("Lstat(%v) before Open = %v, %v", path, before, beforeErr)
			}

			ctx, cancel := context.WithCancel(context.Background())
			signal := &testfs.SignalContext{Context: ctx, Observed: make(chan struct{})}
			var file gofs.File
			result := make(chan error, 1)
			v.mu.Lock()
			go func() {
				var err error
				file, err = v.Open(signal, path, tt.opts)
				result <- err
			}()
			select {
			case <-signal.Observed:
				cancel()
				v.mu.Unlock()
			case <-time.After(5 * time.Second):
				cancel()
				v.mu.Unlock()
				t.Fatal("Open did not consult its context before waiting for the tree lock")
			}
			var err error
			select {
			case err = <-result:
			case <-time.After(5 * time.Second):
				t.Fatal("Open did not return after releasing the tree lock")
			}
			if file != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled Open(%v) = %v, %v", path, file, err)
			}
			if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone {
				t.Fatalf("canceled Open(%v) = %v, %v", path, code, effect)
			}
			after, afterErr := v.Lstat(context.Background(), path)
			if after != before || afterErr != beforeErr {
				t.Fatalf("Lstat(%v) after cancellation = %v, %v, want %v, %v", path, after, afterErr, before, beforeErr)
			}
		})
	}
}

func TestMemoryCanceledCreateAtInsertion(t *testing.T) {
	v := memoryFixture()
	path := gofs.MustPath("/dir/new")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// Exercise the publication check with the namespace lock already held,
	// as when cancellation follows Open's initial context check.
	v.mu.Lock()
	node, err := v.selectFileLocked(path, memoryOpen{create: true, write: true}, ctx.Done(), true)
	v.mu.Unlock()
	if node != nil || err != context.Canceled {
		t.Fatalf("canceled file selection = %v, %v", node, err)
	}
	if _, err := v.Lstat(context.Background(), path); err != gofs.ErrNotExist {
		t.Fatalf("Lstat after canceled creation = %v, want ErrNotExist", err)
	}
}

func TestMemoryCancelBeforeCreateRecheck(t *testing.T) {
	checkCreateRecheck(t, "new", true)
}

func FuzzMemoryCreateRecheck(f *testing.F) {
	f.Add("new", true)
	f.Add("byte-\xff", false)
	f.Fuzz(checkCreateRecheck)
}

// Hold a read lock so Open can observe a vacant slot but must queue
// for the write lock before publishing.
func checkCreateRecheck(t *testing.T, suffix string, exclusive bool) {
	t.Helper()
	v := memoryFixture()
	defer v.Close()
	name := "new-" + strings.NewReplacer("/", "_", "\x00", "_").Replace(suffix)
	p := gofs.MustPath("/dir/" + name)
	cancelWaitingWriter(t, v.mu, gofs.ErrExist, func(ctx context.Context) error {
		h, err := v.Open(ctx, p, gofs.OpenOptions{Create: true, Exclusive: exclusive})
		if h != nil {
			h.Close()
			return errors.New("canceled creation returned a handle")
		}
		return err
	})
	if _, err := v.Lstat(context.Background(), p); err != gofs.ErrNotExist {
		t.Fatalf("slot after canceled creation: %v", err)
	}
}

// A second reader can enter until the writer queues. Cancel while the
// first read lock still keeps the mutation from reaching its commit point.
func cancelWaitingWriter(t *testing.T, mu *sync.RWMutex, cause error, change func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	result := make(chan error, 1)
	mu.RLock()
	go func() { result <- change(ctx) }()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for mu.TryRLock() {
		mu.RUnlock()
		select {
		case err := <-result:
			mu.RUnlock()
			t.Fatalf("mutation returned before acquiring the write lock: %v", err)
		case <-deadline.C:
			mu.RUnlock()
			t.Fatal("mutation did not wait for the write lock")
		default:
			runtime.Gosched()
		}
	}
	cancel(cause)
	mu.RUnlock()
	select {
	case err := <-result:
		code, effect := gofs.Classify(err)
		if code != nil || effect != gofs.EffectNone || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("canceled mutation = %v (%v, %v)", err, code, effect)
		}
	case <-deadline.C:
		t.Fatal("mutation did not return after releasing the lock")
	}
}

func TestMemoryCancelWhileTruncateWaitsForFile(t *testing.T) {
	for _, create := range []bool{false, true} {
		t.Run(strconv.FormatBool(create), func(t *testing.T) {
			checkMemoryCancelWhileTruncateWaitsForFile(t, create)
		})
	}
}

func checkMemoryCancelWhileTruncateWaitsForFile(t *testing.T, create bool) {
	t.Helper()
	v := memoryFixture()
	path := gofs.MustPath("/dir/inner")
	node := v.root.dir.children[gofs.MustName("dir")].dir.children[gofs.MustName("inner")]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type result struct {
		file gofs.File
		err  error
	}
	out := make(chan result, 1)
	node.mu.RLock()
	go func() {
		f, err := v.Open(ctx, path, gofs.OpenOptions{Write: true, Truncate: true, Create: create})
		out <- result{f, err}
	}()
	// TryRLock fails once Open is waiting for the file write lock, after
	// passing the namespace cancellation check.
	deadline := time.Now().Add(5 * time.Second)
	for node.mu.TryRLock() {
		node.mu.RUnlock()
		if time.Now().After(deadline) {
			node.mu.RUnlock()
			t.Fatal("Open did not wait for the file lock")
		}
		runtime.Gosched()
	}
	// A truncating open of an existing file can wait for that file while
	// another lookup in the same namespace completes.
	stat := make(chan error, 1)
	go func() {
		_, err := v.Lstat(context.Background(), gofs.Root())
		stat <- err
	}()
	select {
	case err := <-stat:
		if err != nil {
			t.Errorf("Lstat during blocked truncate: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("truncate blocked an unrelated lookup")
	}
	cancel()
	node.mu.RUnlock()

	select {
	case r := <-out:
		var op *gofs.OpError
		if r.file != nil || !errors.Is(r.err, context.Canceled) || !errors.As(r.err, &op) ||
			op.Op != "Open" || op.Path != path || op.Effect != gofs.EffectNone {
			t.Fatalf("canceled truncate = %v, %v", r.file, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Open did not return after releasing the file lock")
	}
	if data := string(node.data); data != "old" {
		t.Fatalf("file after canceled truncate = %q", data)
	}
}

func TestMemoryCancelDuringLstat(t *testing.T) {
	v := memoryFixture()
	child := v.root.dir.children[gofs.MustName("dir")].dir.children[gofs.MustName("inner")]
	ctx, cancel := context.WithCancelCause(context.Background())
	why := errors.New("stop metadata lookup")
	defer cancel(why)

	child.mu.Lock()
	result := make(chan error, 1)
	go func() {
		info, err := v.Lstat(ctx, gofs.MustPath("/dir/inner"))
		if info != (gofs.Info{}) {
			t.Errorf("canceled Lstat returned %+v", info)
		}
		result <- err
	}()
	// Hold the file lock until Lstat has acquired the namespace lock.
	deadline := time.Now().Add(5 * time.Second)
	for v.mu.TryLock() {
		v.mu.Unlock()
		if time.Now().After(deadline) {
			child.mu.Unlock()
			t.Fatal("Lstat did not acquire the namespace lock")
		}
		runtime.Gosched()
	}
	cancel(why)
	child.mu.Unlock()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !errors.Is(err, why) {
			t.Fatalf("Lstat = %v, want cancellation and its cause", err)
		}
		if code, effect := gofs.Classify(err); code != nil || effect != gofs.EffectNone {
			t.Fatalf("Classify = %v, %v", code, effect)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Lstat did not return")
	}
}

func TestMemoryCancelDuringSnapshotCapture(t *testing.T) {
	v := memoryFixture()
	path := gofs.MustPath("/dir")
	name := gofs.MustName("inner")
	child := v.root.dir.children[gofs.MustName("dir")].dir.children[name]
	ctx, cancel := context.WithCancelCause(context.Background())
	why := errors.New("stop directory snapshot")
	defer cancel(why)

	type result struct {
		cursor gofs.Dir
		err    error
	}
	results := make(chan result, 1)
	open := func(ctx context.Context) {
		go func() {
			d, err := v.OpenDir(ctx, path)
			results <- result{d, err}
		}()
	}
	awaitOpen := func() result {
		select {
		case r := <-results:
			return r
		case <-time.After(5 * time.Second):
			t.Fatal("OpenDir did not return")
			return result{}
		}
	}

	child.mu.Lock()
	open(ctx)
	// Wait for the file read-lock call to appear in the capture stack. At
	// this point OpenDir has passed both earlier cancellation checks.
	deadline := time.Now().Add(5 * time.Second)
	var stacks []runtime.StackRecord
	for {
		n, ok := runtime.GoroutineProfile(stacks)
		if !ok {
			stacks = make([]runtime.StackRecord, n)
		} else if memoryCaptureWaitingForFile(stacks[:n]) {
			break
		}
		if time.Now().After(deadline) {
			child.mu.Unlock()
			t.Fatal("OpenDir did not reach the child file lock")
		}
		runtime.Gosched()
	}
	cancel(why)
	child.mu.Unlock()

	r := awaitOpen()
	if r.cursor != nil {
		closeNamespaceHandle(t, r.cursor)
		t.Fatalf("canceled OpenDir returned a cursor with %v", r.err)
	}
	if !errors.Is(r.err, context.Canceled) || !errors.Is(r.err, why) {
		t.Fatalf("OpenDir = %v, want cancellation and its cause", r.err)
	}
	if code, effect := gofs.Classify(r.err); code != nil || effect != gofs.EffectNone {
		t.Fatalf("Classify = %v, %v, want nil / EffectNone", code, effect)
	}
	if !v.mu.TryLock() {
		t.Fatal("canceled OpenDir retained the namespace lock")
	}
	v.mu.Unlock()

	open(context.Background())
	r = awaitOpen()
	if r.err != nil || r.cursor == nil {
		t.Fatalf("fresh OpenDir = (%v, %v)", r.cursor, r.err)
	}
	defer closeNamespaceHandle(t, v)
	defer closeNamespaceHandle(t, r.cursor)
	checkNamespaceEntries(t, r.cursor, namespaceEntries(map[gofs.Name]string{name: "old"}), 1)
}

func memoryCaptureWaitingForFile(stacks []runtime.StackRecord) bool {
	for _, stack := range stacks {
		frames := runtime.CallersFrames(stack.Stack())
		var reading bool
		for more := true; more; {
			var frame runtime.Frame
			frame, more = frames.Next()
			if frame.Function == "sync.(*RWMutex).RLock" {
				reading = true
			}
			if reading && strings.HasSuffix(frame.Function, ".captureMemoryInfo") {
				return true
			}
		}
	}
	return false
}

func TestMemoryCanceledSnapshotSkipsChildLocks(t *testing.T) {
	v := memoryFixture()
	dir := v.root.dir.children[gofs.MustName("dir")]
	child := dir.dir.children[gofs.MustName("inner")]
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Queue OpenDir behind another snapshot, with a child still busy writing.
	child.mu.Lock()
	defer child.mu.Unlock()
	dir.mu.RLock()
	result := make(chan error, 1)
	go func() {
		d, err := v.OpenDir(ctx, gofs.MustPath("/dir"))
		if d != nil {
			_ = d.Close()
			err = errors.New("canceled OpenDir returned a cursor")
		}
		result <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for dir.mu.TryRLock() {
		dir.mu.RUnlock()
		if time.Now().After(deadline) {
			dir.mu.RUnlock()
			t.Fatal("OpenDir did not reach the snapshot lock")
		}
		runtime.Gosched()
	}
	cancel()
	dir.mu.RUnlock()
	select {
	case err := <-result:
		var op *gofs.OpError
		if !errors.Is(err, context.Canceled) || !errors.As(err, &op) || op.Op != "OpenDir" || op.Path != gofs.MustPath("/dir") {
			t.Fatalf("OpenDir = %v, want context cancellation for /dir", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled snapshot waited for a child file")
	}
	if !v.mu.TryLock() {
		t.Fatal("canceled snapshot retained the namespace lock")
	}
	v.mu.Unlock()
	if !dir.mu.TryLock() {
		t.Fatal("canceled snapshot retained the directory lock")
	}
	dir.mu.Unlock()
}

func TestMemoryCanceledSnapshotReleasesCapturedFiles(t *testing.T) {
	first := &memoryNode{kind: gofs.KindFile}
	busy := &memoryNode{kind: gofs.KindFile}
	last := &memoryNode{kind: gofs.KindFile}
	// Sample the directory before the first observable file lock. It belongs
	// to the captured prefix but needs no unlock.
	dir := &memoryNode{kind: gofs.KindDirectory}
	snapshot := []memoryDirEntry{{node: dir}, {node: first}, {node: busy}, {node: last}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	busy.mu.Lock()
	last.mu.Lock()
	defer last.mu.Unlock()
	finished := make(chan struct{})
	go func() {
		captureMemoryInfo(snapshot, ctx.Done())
		close(finished)
	}()

	// The busy file keeps the first file frozen while we cancel. Keep the
	// last file locked until the capture returns.
	deadline := time.Now().Add(5 * time.Second)
	for first.mu.TryLock() {
		first.mu.Unlock()
		if time.Now().After(deadline) {
			busy.mu.Unlock()
			t.Fatal("snapshot did not acquire the first file")
		}
		runtime.Gosched()
	}
	cancel()
	busy.mu.Unlock()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("canceled snapshot waited for the last file")
	}
	if snapshot[0].info.kind != gofs.KindDirectory || snapshot[3].node != last {
		t.Fatal("cancellation lost a sampled directory or consumed the untouched suffix")
	}
	for i, entry := range snapshot[:3] {
		if entry.node != nil {
			t.Fatalf("captured entry %d retained its node after releasing the locks", i)
		}
	}
	for _, child := range []*memoryNode{first, busy} {
		if !child.mu.TryLock() {
			t.Fatal("canceled snapshot left a file locked")
		}
		child.mu.Unlock()
	}
}

func fixtureDirectory() *memoryNode {
	return &memoryNode{
		kind: gofs.KindDirectory, mode: fs.ModeDir | 0700,
		dir: &memoryDirectory{children: make(map[gofs.Name]*memoryNode)},
	}
}

// Include a special node unavailable through public creation. Build the fixture
// before handing out any references, then exercise the normal public methods.
func memoryFixture() *memoryFS {
	v := NewMemory().(*memoryFS)
	v.root.dir = &memoryDirectory{children: make(map[gofs.Name]*memoryNode)}
	child := fixtureDirectory()
	child.dir.children[gofs.MustName("inner")] = &memoryNode{kind: gofs.KindFile, mode: 0600, data: []byte("old")}
	v.root.dir.children[gofs.MustName("dir")] = child
	v.root.dir.children[gofs.MustName("link")] = &memoryNode{kind: gofs.KindSymlink, mode: fs.ModeSymlink}
	v.root.dir.children[gofs.MustName("fifo")] = &memoryNode{kind: gofs.KindOther, mode: fs.ModeNamedPipe}
	return v
}

func TestMemoryDirectoryEntryKinds(t *testing.T) {
	ctx := context.Background()
	v := memoryFixture()
	if f, err := v.Open(ctx, gofs.MustPath("/fifo"), gofs.OpenOptions{}); f != nil || err != gofs.ErrNotSupported {
		t.Fatalf("ordinary FIFO open = %v, %v", f, err)
	}
	d, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	want := []gofs.Entry{
		{Name: gofs.MustName("dir"), Info: gofs.Info{Kind: gofs.KindDirectory, Mode: fs.ModeDir | 0700, ModeKnown: true}},
		{Name: gofs.MustName("fifo"), Info: gofs.Info{Kind: gofs.KindOther, Mode: fs.ModeNamedPipe, ModeKnown: true}},
		{Name: gofs.MustName("link"), Info: gofs.Info{Kind: gofs.KindSymlink, Mode: fs.ModeSymlink, ModeKnown: true}},
	}
	entries, err := d.ReadDir(ctx, math.MaxInt)
	if err != nil || !slices.Equal(entries, want) {
		t.Fatalf("root entries = %+v, %v, want %+v", entries, err, want)
	}
	if entries, err := d.ReadDir(ctx, 1); len(entries) != 0 || err != io.EOF {
		t.Fatalf("read past the last root entry = %+v, %v", entries, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryCanceledCursorKeepsSnapshotUntilClose(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := memoryFixture()
	dir, err := v.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	first, err := dir.ReadDir(ctx, 1)
	if err != nil || len(first) != 1 {
		t.Fatal(first, err)
	}
	cancel()
	if batch, err := dir.ReadDir(ctx, 1); len(batch) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatal(batch, err)
	}
	if batch, err := dir.ReadDir(context.Background(), 0); err != nil || len(batch) != 2 || first[0].Name != gofs.MustName("dir") {
		t.Fatal("canceled cursor lost the snapshot or changed a delivered entry")
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if err := v.Close(); err != nil {
		t.Fatal(err)
	}
}

var lookupPaths = []string{"", "/", "/dir", "/dir/inner", "/link", "/fifo", "/absent", "/dir/inner/x", "/link/x", "/fifo/x", "/absent/x"}

func TestMemoryLookup(t *testing.T) {
	for _, path := range lookupPaths {
		checkMemoryLookup(t, path, false)
		checkMemoryLookup(t, path, true)
	}
}

func FuzzMemoryLookup(f *testing.F) {
	for _, s := range lookupPaths {
		f.Add(s, false, uint8(0), uint8(0))
		f.Add(s, true, uint8(0), uint8(0))
	}
	f.Add("nested", true, uint8(1), uint8(0)) // Create /dir/nested/file.
	f.Add("nested/\xff/leaf", false, uint8(1), uint8(4))
	f.Add("nested/\xff/leaf", false, uint8(2), uint8(5))
	f.Fuzz(func(t *testing.T, spelling string, exclusive bool, subview, blocker uint8) {
		checkMemoryLookup(t, spelling, exclusive)
		checkMemoryNestedLookup(t, spelling, subview, blocker)
	})
}

func checkMemoryNestedLookup(t *testing.T, spelling string, subview, blocker uint8) {
	t.Helper()
	ctx := context.Background()
	v := NewMemory().(*memoryFS)
	defer closeNamespaceHandle(t, v)

	// Build a valid chain from arbitrary bytes and reserve "blocked" for a
	// sibling of the chain. Bound fixture size independently of fuzz input.
	dirs := []string{"dir"}
	parts := strings.Split(spelling[:min(len(spelling), 256)], "/")
	for _, part := range parts[:min(len(parts), 15)] {
		part = strings.ReplaceAll(part, "\x00", "_")
		switch part {
		case "", ".", "..", "blocked":
			part = "_" + part
		}
		dirs = append(dirs, part)
	}
	subIndex := int(subview) % len(dirs)
	blockIndex := subIndex + int(blocker/3)%(len(dirs)-subIndex)
	var blockParent *memoryNode
	node := v.root
	node.dir = &memoryDirectory{children: make(map[gofs.Name]*memoryNode)}
	for i, part := range dirs {
		child := fixtureDirectory()
		node.dir.children[gofs.MustName(part)] = child
		node = child
		if i == blockIndex {
			blockParent = node
		}
	}
	blockName := gofs.MustName("blocked")
	wantErr := gofs.ErrNotExist
	switch blocker % 3 {
	case 1:
		blockParent.dir.children[blockName] = &memoryNode{kind: gofs.KindFile, mode: 0600, data: []byte("keep")}
		wantErr = gofs.ErrNotDir
	case 2:
		blockParent.dir.children[blockName] = &memoryNode{kind: gofs.KindSymlink, mode: fs.ModeSymlink}
		wantErr = gofs.ErrSymlink
	}

	subPath := gofs.MustPath("/" + strings.Join(dirs[:subIndex+1], "/"))
	child, err := v.Sub(ctx, subPath)
	if err != nil || child == nil {
		t.Fatalf("Sub(%q) = (%v, %v)", subPath, child, err)
	}
	defer closeNamespaceHandle(t, child)

	fileParts := append(dirs, "file")
	filePath := gofs.MustPath("/" + strings.Join(fileParts, "/"))
	opts := gofs.OpenOptions{Write: true, Create: true, Exclusive: true}
	h, err := v.Open(ctx, filePath, opts)
	if err != nil || h == nil {
		t.Fatalf("Open(%q) for creation = (%v, %v)", filePath, h, err)
	}
	defer closeNamespaceHandle(t, h)
	if n, err := h.Write([]byte("data")); n != 4 || err != nil {
		t.Fatalf("Write(%q) = (%d, %v), want (4, nil)", filePath, n, err)
	}

	blockParts := append(slices.Clone(dirs[:blockIndex+1]), blockName.String())
	wantInfo := gofs.Info{Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, Size: 4, SizeKnown: true}
	for _, entry := range []struct {
		view gofs.FS
		skip int
	}{{v, 0}, {child, subIndex + 1}} {
		path := gofs.MustPath("/" + strings.Join(fileParts[entry.skip:], "/"))
		if info, err := entry.view.Lstat(ctx, path); err != nil || info != wantInfo {
			t.Fatalf("Lstat(%q) = (%+v, %v), want %+v", path, info, err, wantInfo)
		}
		blocked := gofs.MustPath("/" + strings.Join(blockParts[entry.skip:], "/"))
		before, beforeErr := entry.view.Lstat(ctx, blocked)
		path = gofs.MustPath(blocked.String() + "/child")
		file, err := entry.view.Open(ctx, path, opts)
		if file != nil {
			defer closeNamespaceHandle(t, file)
		}
		code, effect := gofs.Classify(err)
		if file != nil || !errors.Is(err, wantErr) || code != wantErr || effect != gofs.EffectNone {
			t.Fatalf("Open(%q) = (%v, %v), want nil and %v / EffectNone", path, file, err, wantErr)
		}
		if info, err := entry.view.Lstat(ctx, blocked); info != before || err != beforeErr {
			t.Fatalf("Lstat(%q) after refused create = (%+v, %v), want (%+v, %v)", blocked, info, err, before, beforeErr)
		}
	}
}

func checkMemoryLookup(t *testing.T, s string, exclusive bool) {
	ctx := context.Background()
	v := memoryFixture()
	p, parseErr := gofs.ParsePath(s)
	var statErr, dirErr, openErr error
	var kind gofs.Kind
	var exists bool
	if parseErr != nil {
		statErr = gofs.ErrInvalidPath
	} else {
		switch s {
		case "/", "/dir":
			kind, exists = gofs.KindDirectory, true
		case "/dir/inner":
			kind, exists = gofs.KindFile, true
		case "/link":
			kind, exists = gofs.KindSymlink, true
		case "/fifo":
			kind, exists = gofs.KindOther, true
		default:
			statErr = gofs.ErrNotExist
			for _, prefix := range []string{"/link", "/fifo", "/dir/inner"} {
				if p.HasPrefix(gofs.MustPath(prefix)) {
					statErr = gofs.ErrNotDir
					if prefix == "/link" {
						statErr = gofs.ErrSymlink
					}
				}
			}
		}
	}
	info, err := v.Lstat(ctx, p)
	if err != statErr || info.Kind != kind {
		t.Fatal(s, info, err, statErr)
	}
	dirErr, openErr = statErr, statErr
	if exists {
		switch kind {
		case gofs.KindDirectory:
			openErr = gofs.ErrIsDir
		case gofs.KindFile:
			dirErr = gofs.ErrNotDir
		case gofs.KindSymlink:
			dirErr, openErr = gofs.ErrSymlink, gofs.ErrSymlink
		case gofs.KindOther:
			dirErr, openErr = gofs.ErrNotDir, gofs.ErrNotSupported
		}
		if exclusive {
			openErr = gofs.ErrExist
		}
	} else if exclusive && statErr == gofs.ErrNotExist && (p.Parent().IsRoot() || p.Parent() == gofs.MustPath("/dir")) {
		openErr = nil
	}
	dir, err := v.OpenDir(ctx, p)
	if err != dirErr || (dir == nil) != (err != nil) {
		t.Fatal(s, dir, err, dirErr)
	}
	if dir != nil {
		if err = dir.Close(); err != nil {
			t.Fatal(err)
		}
	}
	child, err := v.Sub(ctx, p)
	if err != dirErr || (child == nil) != (err != nil) {
		t.Fatal(s, child, err, dirErr)
	}
	if child != nil {
		if err = child.Close(); err != nil {
			t.Fatal(err)
		}
	}
	h, err := v.Open(ctx, p, gofs.OpenOptions{Read: true, Exclusive: exclusive, Create: exclusive, RegularOnly: true, Coherent: true})
	if err != openErr || (h == nil) != (err != nil) {
		t.Fatal(s, h, err, openErr)
	}
	if h != nil {
		if err = h.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryBoundObjects(t *testing.T) {
	ctx := context.Background()
	v := memoryFixture()
	child, err := v.Sub(ctx, gofs.MustPath("/dir"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := child.Open(ctx, gofs.MustPath("/inner"), gofs.OpenOptions{Read: true, Write: true})
	if err != nil {
		t.Fatal(err)
	}
	// Rebind both names before exercising the issued handles. A fresh lookup
	// through the child sees the replacement, while h retains the old bytes.
	replacement := &memoryNode{kind: gofs.KindFile, mode: 0600, data: []byte("replacement")}
	v.root.dir.children[gofs.MustName("dir")].dir.children[gofs.MustName("inner")] = replacement
	v.root.dir.children[gofs.MustName("dir")] = fixtureDirectory()
	if err = v.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := child.OpenDir(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	current, err := child.Open(ctx, gofs.MustPath("/inner"), gofs.OpenOptions{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	entries, err := d.ReadDir(ctx, math.MaxInt)
	if err != nil || len(entries) != 1 || entries[0].Name.String() != "inner" || entries[0].Info.Size != int64(len("replacement")) {
		t.Fatal(entries, err)
	}
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(h)
	if err != nil || string(data) != "old" {
		t.Fatal(data, err)
	}
	if n, err := h.Write([]byte("!")); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(current)
	if err != nil || string(got) != "replacement" {
		t.Fatal(string(got), err)
	}
	if err = current.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryCloseChildWithLiveHandles(t *testing.T) {
	ctx := context.Background()
	parent := memoryFixture()
	defer closeNamespaceHandle(t, parent)
	dirPath := gofs.MustPath("/dir")
	child, err := parent.Sub(ctx, dirPath)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := parent.Sub(ctx, dirPath)
	if err != nil {
		t.Fatal(err)
	}
	defer closeNamespaceHandle(t, sibling)
	path := gofs.MustPath("/inner")
	f, err := child.Open(ctx, path, gofs.OpenOptions{Write: true, Append: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeNamespaceHandle(t, f)
	dir := openNamespaceDir(t, child, gofs.Root())
	defer closeNamespaceHandle(t, dir)
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}

	if h, err := child.Open(ctx, path, gofs.OpenOptions{Read: true}); h != nil || err != gofs.ErrClosed {
		t.Fatalf("Open on closed child = (%v, %v), want (nil, ErrClosed)", h, err)
	}
	if info, err := child.Lstat(ctx, path); info != (gofs.Info{}) || err != gofs.ErrClosed {
		t.Fatalf("Lstat on closed child = (%+v, %v), want (zero Info, ErrClosed)", info, err)
	}
	if d, err := child.OpenDir(ctx, gofs.Root()); d != nil || err != gofs.ErrClosed {
		t.Fatalf("OpenDir on closed child = (%v, %v), want (nil, ErrClosed)", d, err)
	}
	if sub, err := child.Sub(ctx, gofs.Root()); sub != nil || err != gofs.ErrClosed {
		t.Fatalf("Sub on closed child = (%v, %v), want (nil, ErrClosed)", sub, err)
	}

	if n, err := f.Write([]byte("!")); n != 1 || err != nil {
		t.Fatalf("Write after closing child = (%d, %v), want (1, nil)", n, err)
	}
	want := gofs.Info{Kind: gofs.KindFile, Size: 4, SizeKnown: true, Mode: 0600, ModeKnown: true}
	if info, err := parent.Lstat(ctx, gofs.MustPath("/dir/inner")); err != nil || info != want {
		t.Fatalf("parent Lstat = (%+v, %v), want (%+v, nil)", info, err, want)
	}
	reader, err := sibling.Open(ctx, path, gofs.OpenOptions{Read: true})
	if err != nil {
		t.Fatal(err)
	}
	defer closeNamespaceHandle(t, reader)
	if data, err := io.ReadAll(reader); err != nil || string(data) != "old!" {
		t.Fatalf("read through sibling = (%q, %v), want (old!, nil)", data, err)
	}
	want.Size = 3
	checkNamespaceEntries(t, dir, []gofs.Entry{{Name: gofs.MustName("inner"), Info: want}}, 1)
}

func TestMemoryCancellationDiagnosticsInSubview(t *testing.T) {
	ctx := context.Background()
	parent := memoryFixture()
	defer closeNamespaceHandle(t, parent)
	child, err := parent.Sub(ctx, gofs.MustPath("/dir"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeNamespaceHandle(t, child)
	dir := openNamespaceDir(t, child, gofs.Root())
	defer closeNamespaceHandle(t, dir)
	cause := errors.New("stop inside subview")
	canceled, cancel := context.WithCancelCause(ctx)
	cancel(cause)
	check := func(err error, op string, path gofs.Path) {
		t.Helper()
		var detail *gofs.OpError
		if !errors.As(err, &detail) || detail == nil || detail.Op != op || detail.Path != path {
			t.Fatalf("%s(%q) cancellation = %#v, want OpError for that operation and path", op, path, err)
		}
		code, effect := gofs.Classify(err)
		if code != nil || effect != gofs.EffectNone || !errors.Is(err, context.Canceled) || !errors.Is(err, cause) {
			t.Fatalf("%s(%q) cancellation = %v (%v, %v), want both causes and nil / EffectNone", op, path, err, code, effect)
		}
	}
	path := gofs.MustPath("/inner")
	if f, err := child.Open(canceled, path, gofs.OpenOptions{Read: true}); f != nil {
		t.Fatalf("canceled Open = (%v, %v), want nil file", f, err)
	} else {
		check(err, "Open", path)
	}
	if info, err := child.Lstat(canceled, path); info != (gofs.Info{}) {
		t.Fatalf("canceled Lstat = (%+v, %v), want zero Info", info, err)
	} else {
		check(err, "Lstat", path)
	}
	if d, err := child.OpenDir(canceled, gofs.Root()); d != nil {
		t.Fatalf("canceled OpenDir = (%v, %v), want nil directory", d, err)
	} else {
		check(err, "OpenDir", gofs.Root())
	}
	if sub, err := child.Sub(canceled, gofs.Root()); sub != nil {
		t.Fatalf("canceled Sub = (%v, %v), want nil view", sub, err)
	} else {
		check(err, "Sub", gofs.Root())
	}
	if entries, err := dir.ReadDir(canceled, 1); len(entries) != 0 {
		t.Fatalf("canceled ReadDir = (%v, %v), want no entries", entries, err)
	} else {
		check(err, "ReadDir", gofs.Root())
	}
	check(child.Mkdir(canceled, path, gofs.CreateSecurity{}), "Mkdir", path)
	check(child.Remove(canceled, path), "Remove", path)
	check(child.Rename(canceled, path, gofs.MustPath("/other"), gofs.RenameOptions{}), "Rename", path)
	check(child.CreateSymlink(canceled, path, gofs.NewLinkTarget("x"), gofs.SymlinkOptions{}), "CreateSymlink", path)
	_, err = child.Readlink(canceled, path)
	check(err, "Readlink", path)
	check(child.Chmod(canceled, path, 0600), "Chmod", path)
	owner := gofs.WithPrincipal(gofs.PrincipalID{Authority: "test", Scheme: "user", ID: "1"})
	check(child.Chown(canceled, path, owner, gofs.OptionalPrincipal{}), "Chown", path)
	check(child.SetModTime(canceled, path, time.Time{}), "SetModTime", path)
}

func FuzzMemoryWriteEnd(f *testing.F) {
	f.Add(math.MaxInt, 1)
	f.Add(math.MaxInt-1, 1)
	f.Add(math.MaxInt-2, 2)
	f.Add(0, 0)
	f.Fuzz(func(t *testing.T, start, size int) {
		if start < 0 || size < 0 {
			return
		}
		end, ok := memoryWriteEnd(start, size)
		sum := uint64(start) + uint64(size)
		if ok != (sum <= math.MaxInt) || ok && uint64(end) != sum {
			t.Fatal(start, size, end, ok)
		}
		// On 64-bit platforms the final addressable offset fits in int
		// but exceeds the maximum backing allocation.
		if size > 0 && size <= 64 && (!ok || strconv.IntSize == 64 && end == math.MaxInt) {
			checkMemoryOverflowRefusal(t, start, make([]byte, size))
		}
	})
}

func TestMemoryReadBoundary(t *testing.T) {
	checkMemoryRead(t, []byte("abc"), 3, 0)
	checkMemoryRead(t, []byte("abc"), 1, 4)
	checkMemoryRead(t, []byte("abc"), math.MaxInt, 1)
}

func FuzzMemoryReadBoundary(f *testing.F) {
	f.Add([]byte("abc"), 3, byte(0))
	f.Add([]byte("abc"), 1, byte(4))
	f.Add([]byte("abc"), math.MaxInt, byte(1))
	f.Fuzz(checkMemoryRead)
}

// Compare the locked byte operation against a reader at the same offset,
// including the untouched suffix of the caller's destination.
func checkMemoryRead(t *testing.T, data []byte, offset int, size byte) {
	t.Helper()
	if offset < 0 {
		return
	}
	got := bytes.Repeat([]byte{0xff}, int(size))
	want := bytes.Clone(got)
	reader := bytes.NewReader(data)
	if _, err := reader.Seek(int64(offset), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	n, err := readMemory(data, got, offset)
	count, expectedErr := reader.Read(want)
	if size == 0 {
		expectedErr = nil // gofs permits a zero-length read even past EOF.
	}
	if n != count || err != expectedErr || !bytes.Equal(got, want) {
		t.Fatalf("read at %d = %d, %v, %x, want %d, %v, %x", offset, n, err, got, count, expectedErr, want)
	}
}

func TestMemoryWriteGrowth(t *testing.T) {
	for _, tc := range []struct {
		capacity, start int
		want            string
	}{
		{3, 1, "axyz"},           // Replace a suffix while growing.
		{3, 3, "abcxyz"},         // Append into new storage.
		{8, 3, "abcxyz"},         // Append within capacity.
		{8, 5, "abc\x00\x00xyz"}, // Clear a gap in reused storage.
		{4, 5, "abc\x00\x00xyz"}, // Clear a gap after reallocation.
	} {
		backing := []byte("abcdefgh")
		data := backing[:3:tc.capacity]
		payload := []byte("xyz")
		got, end, ok := writeMemory(data, payload, tc.start)
		if !ok || end != len(tc.want) || string(got) != tc.want {
			t.Fatalf("capacity %d, start %d: got %q, %d, %t, want %q", tc.capacity, tc.start, got, end, ok, tc.want)
		}
		if end <= tc.capacity && &got[0] != &backing[0] {
			t.Fatalf("write ending at %d did not reuse capacity %d", end, tc.capacity)
		}
		payload[0] = '!'
		if string(got) != tc.want {
			t.Fatal("write retained the caller's buffer")
		}
	}
}

// Model overwrites, suffix replacements and sparse writes with a fresh
// zero-filled slice. The implementation may instead reuse stale capacity.
func FuzzMemoryWriteGrowth(f *testing.F) {
	for _, start := range []uint16{0, 2, 3, 5, 8, 9} {
		f.Add(uint16(3), uint16(5), start, []byte("xyz"))
	}
	f.Add(uint16(4096), uint16(0), uint16(4096), []byte("x"))
	f.Add(uint16(4096), uint16(0), uint16(4095), []byte("xyz"))
	f.Fuzz(func(t *testing.T, length, spare, offset uint16, payload []byte) {
		n, start := int(length), int(offset)
		payload = payload[:min(len(payload), 8192)]
		capacity := n + int(spare)
		data := bytes.Repeat([]byte{0xff}, capacity)[:n:capacity]
		for i := range data {
			data[i] = byte(i)
		}
		end := start + len(payload)
		want := make([]byte, max(n, end))
		copy(want, data)
		copy(want[start:], payload)
		got, next, ok := writeMemory(data, payload, start)
		if !ok || next != end || !bytes.Equal(got, want) {
			t.Fatalf("write %d bytes at %d in len=%d cap=%d: got len=%d end=%d ok=%t", len(payload), start, n, cap(data), len(got), next, ok)
		}
	})
}

func TestUnrepresentableMemorySnapshot(t *testing.T) {
	if records, ok := allocateRecords(math.MaxInt); ok || records != nil {
		t.Fatal("unexpectedly allocated unrepresentable capture records")
	}
	if entries, ok := allocateEntries(math.MaxInt); ok || entries != nil {
		t.Fatal("unexpectedly allocated an unrepresentable snapshot")
	}
	p := gofs.MustPath("/dir")
	err := snapshotTooLarge(p)
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Op != "OpenDir" || op.Path != p || op.Code != nil ||
		op.Effect != gofs.EffectNone || op.Err == nil || op.Err.Error() == "" {
		t.Fatalf("snapshot allocation failure = %+v", err)
	}
}

func TestMemoryOverflowRefusal(t *testing.T) {
	if n, ok := memoryResizeLength(math.MaxInt); !ok || n != math.MaxInt {
		t.Fatalf("maximum representable length = %d, %t", n, ok)
	}
	checkMemoryOverflowRefusal(t, math.MaxInt, []byte{7})
	if strconv.IntSize == 64 {
		// The sum fits in int but the backing allocation exceeds maxAlloc.
		checkMemoryOverflowRefusal(t, math.MaxInt-1, []byte{7})
	}
}

func checkMemoryOverflowRefusal(t *testing.T, start int, data []byte) {
	t.Helper()
	v := memoryFixture()
	h, err := v.Open(context.Background(), gofs.MustPath("/dir/inner"), gofs.OpenOptions{Write: true})
	if err != nil {
		t.Fatal(err)
	}
	f := h.(*memoryFile)
	f.offset = start
	n, err := h.Write(data)
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Op != "Write" || op.Code != nil || op.Effect != gofs.EffectNone || n != 0 || f.offset != start || string(f.node.data) != "old" {
		t.Fatal(n, err)
	}
	if err = h.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMemorySubCreate(t *testing.T) {
	ctx := context.Background()
	parent := memoryFixture()
	child, err := parent.Sub(ctx, gofs.MustPath("/dir"))
	if err != nil {
		t.Fatal(err)
	}
	// "/link" is occupied in the parent but vacant in the child.
	name := gofs.MustPath("/link")
	f, err := child.Open(ctx, name, gofs.OpenOptions{Write: true, Create: true, Exclusive: true})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if err = child.Close(); err != nil {
		t.Fatal(err)
	}
	original, err := parent.Lstat(ctx, name)
	if err != nil || original.Kind != gofs.KindSymlink {
		t.Fatal(original, err)
	}
	created, err := parent.Lstat(ctx, gofs.MustPath("/dir/link"))
	if err != nil || created.Kind != gofs.KindFile {
		t.Fatal(created, err)
	}
	if err = parent.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryExclusiveCreatePrecedesPermissions(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode gofs.Mode
	}{
		{"no access", 0},
		{"write only", 0200},
		{"read only", 0400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			v := memoryFixture()
			defer closeNamespaceHandle(t, v)
			path := gofs.MustPath("/dir/inner")
			// Keep a reader from fixture setup so even the mode 0000 case
			// can check the original bytes through File.
			reader, err := v.Open(ctx, path, gofs.OpenOptions{Read: true})
			if err != nil {
				t.Fatal(err)
			}
			defer closeNamespaceHandle(t, reader)
			v.root.dir.children[gofs.MustName("dir")].dir.children[gofs.MustName("inner")].mode = tc.mode
			before, err := v.Lstat(ctx, path)
			if err != nil {
				t.Fatal(err)
			}

			opts := gofs.OpenOptions{Read: true, Write: true, Create: true, Exclusive: true, Truncate: true}
			file, err := v.Open(ctx, path, opts)
			if file != nil {
				defer closeNamespaceHandle(t, file)
			}
			code, effect := gofs.Classify(err)
			if file != nil || !errors.Is(err, gofs.ErrExist) || code != gofs.ErrExist || effect != gofs.EffectNone {
				t.Fatalf("exclusive Open = (%v, %v), want nil and ErrExist / EffectNone", file, err)
			}
			if after, err := v.Lstat(ctx, path); err != nil || after != before {
				t.Fatalf("Lstat after refusal = (%+v, %v), want %+v", after, err, before)
			}
			if data, err := io.ReadAll(reader); err != nil || string(data) != "old" {
				t.Fatalf("read after refusal = (%q, %v), want (old, nil)", data, err)
			}
		})
	}
}

func TestMemoryCancelBeforeResize(t *testing.T) {
	v := memoryFixture()
	defer v.Close()
	f, err := v.Open(context.Background(), gofs.MustPath("/dir/inner"), gofs.OpenOptions{Read: true, Write: true})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	node := f.(*memoryFile).node
	cancelWaitingWriter(t, &node.mu, gofs.ErrNotExist, func(ctx context.Context) error {
		return f.Truncate(ctx, 0)
	})
	if data, err := io.ReadAll(f); err != nil || string(data) != "old" {
		t.Fatalf("after cancellation: %q, %v", data, err)
	}
	if err := f.Truncate(context.Background(), 0); err != nil || node.data != nil {
		t.Fatalf("truncate to zero retained capacity %d, error %v", cap(node.data), err)
	}
}

func TestMemoryCanceledEntryInsertion(t *testing.T) {
	v := memoryFixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := gofs.MustPath("/dir/new")
	v.mu.Lock()
	err := v.insertEntry(p, gofs.CreateSecurity{}, gofs.KindDirectory, gofs.LinkTarget{}, ctx.Done())
	v.mu.Unlock()
	if err != context.Canceled {
		t.Fatalf("canceled insertion: %v", err)
	}
	if _, err := v.Lstat(context.Background(), p); err != gofs.ErrNotExist {
		t.Fatalf("after cancellation: %v", err)
	}
}

func TestMemoryAppendCapacity(t *testing.T) {
	// Exercise the bounded growth policy at and between powers of two.
	for _, tc := range []struct{ prefix, extra, capacity int }{
		{4096, 1, 8192},
		{4096, 4096, 8192},
		{8192, 1, 16384},
		{1 << 19, 1 << 19, 1 << 20},
	} {
		data := bytes.Repeat([]byte{'a'}, tc.prefix)
		data = data[:len(data):len(data)]
		payload := bytes.Repeat([]byte{'b'}, tc.extra)
		got, end, ok := writeMemory(data, payload, len(data))
		if !ok || end != tc.prefix+tc.extra || len(got) != end || cap(got) != tc.capacity ||
			!bytes.Equal(got[:tc.prefix], data) || !bytes.Equal(got[tc.prefix:], payload) {
			t.Fatalf("append %+v: len=%d cap=%d end=%d ok=%t", tc, len(got), cap(got), end, ok)
		}
	}
}

func TestMemoryNativeGrowth(t *testing.T) {
	// Outside the medium append policy, compare against the running
	// Go version's append growth instead of assuming an allocator size.
	for _, tc := range []struct{ length, start, extra int }{
		{4095, 4095, 1},       // Exactly 4 KiB.
		{1 << 20, 1 << 20, 1}, // Larger than 1 MiB.
		{4096, 4095, 2},       // Replace the last byte.
		{2048, 2048, 2049},    // Payload larger than the buffer.
	} {
		data := make([]byte, tc.length)
		p := make([]byte, tc.extra)
		want := append(data[:tc.start], p...)
		got, _, ok := writeMemory(data, p, tc.start)
		if !ok || cap(got) != cap(want) {
			t.Errorf("growth %+v: capacity %d, ok=%t, want %d", tc, cap(got), ok, cap(want))
		}
	}
}

func TestMemorySnapshotOrderRefresh(t *testing.T) {
	v := NewMemory().(*memoryFS)
	defer v.Close()
	ctx := context.Background()
	scan := func() []gofs.Entry {
		t.Helper()
		entries, err := v.directorySnapshot(ctx, gofs.Root())
		if err != nil {
			t.Fatal(err)
		}
		return entries
	}
	for i := range inlineSnapshotSize {
		if err := v.Mkdir(ctx, gofs.MustPath("/d"+strconv.Itoa(i)), gofs.CreateSecurity{}); err != nil {
			t.Fatal(err)
		}
	}
	if entries := scan(); len(entries) != inlineSnapshotSize || v.root.dir.order != nil {
		t.Fatal("inline scan retained an order or missed entries")
	}
	a, b := gofs.MustPath("/a"), gofs.MustPath("/b")
	if err := v.Mkdir(ctx, a, gofs.CreateSecurity{}); err != nil {
		t.Fatal(err)
	}
	first := scan()
	cache := v.root.dir.order
	if cache == nil || len(cache.load()) != len(first) || first[0].Name.String() != "a" {
		t.Fatal("large scan did not publish the sorted names")
	}
	if err := v.Chmod(ctx, a, 0500); err != nil {
		t.Fatal(err)
	}
	if entries := scan(); entries[0].Info.Mode.Perm() != 0500 || first[0].Info.Mode.Perm() != 0700 {
		t.Fatal("cached order did not preserve independent metadata snapshots")
	}
	if v.root.dir.order != cache {
		t.Fatal("metadata change discarded the name order")
	}
	if err := v.Rename(ctx, a, b, gofs.RenameOptions{}); err != nil {
		t.Fatal(err)
	}
	if v.root.dir.order != nil {
		t.Fatal("rename retained the old order")
	}
	// Even an equal-length stale order must fall back to a fresh scan.
	v.root.dir.order = cache
	if entries := scan(); len(entries) != len(first) || entries[0].Name.String() != "b" || entries[0].Info.Mode.Perm() != 0500 {
		t.Fatalf("scan after rename: %v", entries)
	}
}
