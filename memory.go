package gofs

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// memoryInfo stores only the metadata known to this backend. Directory
// snapshots can sort these small records before allocating public entries.
type memoryInfo struct {
	size int
	mode Mode
	kind Kind
}

func (n *memoryNode) info() memoryInfo {
	return memoryInfo{kind: n.kind, mode: n.mode, size: len(n.data)}
}

func (i memoryInfo) publicInfo() Info {
	return Info{Kind: i.kind, Mode: i.mode, ModeKnown: true, Size: int64(i.size), SizeKnown: i.kind == KindFile}
}

// nilContext handles typed nils before invoking caller-supplied methods.
func nilContext(ctx context.Context) bool {
	switch v := reflect.ValueOf(ctx); v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}

// lockPath validates the operands and returns Done with lock held on success.
// Context methods can run caller code. Capture Done before taking the lock
// and retrieve the cancellation cause after releasing it.
func (v *memoryFS) lockPath(ctx context.Context, op string, path Path, lock sync.Locker) (<-chan struct{}, error) {
	if nilContext(ctx) {
		return nil, ErrInvalidOptions
	}
	if !path.IsValid() {
		return nil, ErrInvalidPath
	}
	done := ctx.Done()
	lock.Lock()
	if v.root == nil {
		lock.Unlock()
		return nil, ErrClosed
	}
	select {
	case <-done:
		lock.Unlock()
		return nil, contextError(ctx, op, path, ctx.Err())
	default:
		return done, nil
	}
}

// lookup returns the selected node, or its parent and a vacant final slot.
// The caller has successfully acquired the tree lock through lockPath and
// holds it throughout lookup and any subsequent insert.
func (v *memoryFS) lookup(path Path) (node, parent *memoryNode, leaf Name, err error) {
	node = v.root
	// Stop at the first failing directory. A deep rejected path should not
	// require copying its remaining components while holding the tree lock.
	for rest := strings.TrimPrefix(path.String(), "/"); rest != ""; {
		if err := node.directoryError(); err != nil {
			return nil, nil, Name{}, err
		}
		component, tail, _ := strings.Cut(rest, "/")
		parent, leaf = node, Name{component: component}
		node = node.children[leaf]
		rest = tail
	}
	return node, parent, leaf, nil
}

func (n *memoryNode) directoryError() error {
	switch {
	case n == nil:
		return ErrNotExist
	case n.kind == KindSymlink:
		return ErrSymlink
	case n.kind != KindDirectory:
		return ErrNotDir
	default:
		return nil
	}
}

func (v *memoryFS) selectFile(ctx context.Context, path Path, opts OpenOptions) (*memoryNode, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	// Only creation can change a directory slot.
	lock := v.mu.RLocker()
	if opts.Create {
		lock = v.mu
	}
	done, err := v.lockPath(ctx, "Open", path, lock)
	if err != nil {
		return nil, err
	}
	node, err := v.selectFileLocked(path, opts, done)
	lock.Unlock()
	if err == context.Canceled {
		return nil, contextError(ctx, "Open", path, ctx.Err())
	}
	return node, err
}

func (v *memoryFS) selectFileLocked(path Path, opts OpenOptions, done <-chan struct{}) (*memoryNode, error) {
	node, parent, name, err := v.lookup(path)
	if err != nil {
		return nil, err
	}
	if node != nil {
		if opts.Truncate && !opts.Exclusive && node.kind == KindFile {
			node.mu.Lock()
			defer node.mu.Unlock()
			// Truncation can wait for an ongoing write after lookup.
			select {
			case <-done:
				return nil, context.Canceled
			default:
			}
		}
		return node.openExisting(opts)
	}
	if !opts.Create {
		return nil, ErrNotExist
	}
	if opts.Security.Owner.Set || opts.Security.Group.Set {
		return nil, ErrNotSupported
	}
	mode := Mode(0600)
	if opts.Security.Perm.Set {
		mode = opts.Security.Perm.Value
	}
	node = &memoryNode{kind: KindFile, mode: mode}
	// Keep only the leaf bytes. The name from lookup borrows the full path's storage.
	name = Name{component: strings.Clone(name.component)}
	// Lookup and copying a long leaf can take time. Check before publishing
	// the new node, while the final slot is still reserved by the write lock.
	select {
	case <-done:
		return nil, context.Canceled
	default:
	}
	if parent.children == nil {
		parent.children = make(map[Name]*memoryNode)
	}
	parent.children[name] = node
	return node, nil
}

func (v *memoryFS) Lstat(ctx context.Context, path Path) (Info, error) {
	done, err := v.lockPath(ctx, "Lstat", path, v.mu.RLocker())
	if err != nil {
		return Info{}, err
	}
	info, err := v.statLocked(path)
	v.mu.RUnlock()
	if err != nil {
		return Info{}, err
	}
	select {
	case <-done:
		return Info{}, contextError(ctx, "Lstat", path, ctx.Err())
	default:
		return info.publicInfo(), nil
	}
}

// statLocked samples the metadata while the namespace read lock pins the name.
func (v *memoryFS) statLocked(path Path) (memoryInfo, error) {
	n, _, _, err := v.lookup(path)
	if err != nil {
		return memoryInfo{}, err
	}
	if n == nil {
		return memoryInfo{}, ErrNotExist
	}
	if n.kind == KindFile {
		n.mu.RLock()
		defer n.mu.RUnlock()
	}
	return n.info(), nil
}

func (v *memoryFS) directory(path Path) (*memoryNode, error) {
	n, _, _, err := v.lookup(path)
	if err != nil {
		return nil, err
	}
	return n, n.directoryError()
}

func (v *memoryFS) Sub(ctx context.Context, path Path) (FS, error) {
	if _, err := v.lockPath(ctx, "Sub", path, v.mu.RLocker()); err != nil {
		return nil, err
	}
	defer v.mu.RUnlock()
	n, err := v.directory(path)
	if err != nil {
		return nil, err
	}
	return &memoryFS{mu: v.mu, root: n}, nil
}

type memoryDirEntry struct {
	name Name
	node *memoryNode
	info memoryInfo
}

// captureMemoryInfo freezes each size as it is sampled. The samples describe
// one instant when the last file lock is acquired. On cancellation, release
// the captured prefix before trying another file. The caller pins the child
// map and serializes captures of the same directory.
func captureMemoryInfo(snapshot []memoryDirEntry, done <-chan struct{}) {
capture:
	for i := range snapshot {
		select {
		case <-done:
			snapshot = snapshot[:i] // Only this prefix needs unlocking.
			break capture
		default:
		}
		child := snapshot[i].node
		if child.kind == KindFile {
			child.mu.RLock()
		}
		snapshot[i].info = child.info()
	}
	for i := range snapshot {
		child := snapshot[i].node
		if child.kind == KindFile {
			child.mu.RUnlock()
		}
		snapshot[i].node = nil
	}
}

// Reusing the backing array can expose stale bytes. When a write past
// EOF needs new storage, append zeros once and copy only the live prefix.
func growMemory(data []byte, end int) (grown []byte, ok bool) {
	if end <= cap(data) {
		return data[:end], true
	}
	return reserveMemory(data, end)
}

// Keep the recovery boundary off the common in-capacity append path.
func reserveMemory(data []byte, end int) (grown []byte, ok bool) {
	defer func() {
		if recover() != nil {
			grown, ok = data, false
		}
	}()
	return append(data, make([]byte, end-len(data))...), true
}

// When the payload extends beyond capacity, append can allocate and copy
// directly without first zeroing the bytes that the write will replace.
// The old backing array remains untouched if allocation fails.
func appendMemory(data, p []byte, start int) (grown []byte, ok bool) {
	defer func() {
		if recover() != nil {
			grown, ok = data, false
		}
	}()
	return append(data[:start], p...), true
}

func snapshotTooLarge(path Path) error {
	return &OpError{Op: "OpenDir", Path: path, Effect: EffectNone, Err: errors.New("directory snapshot exceeds addressable memory")}
}

func (v *memoryFS) directorySnapshot(ctx context.Context, path Path) ([]Entry, error) {
	done, err := v.lockPath(ctx, "OpenDir", path, v.mu.RLocker())
	if err != nil {
		return nil, err
	}
	n, err := v.directory(path)
	if err != nil || len(n.children) == 0 {
		v.mu.RUnlock()
		return nil, err
	}
	// Serialize captures of this directory so scans cannot acquire the same
	// file locks in different orders. Each file belongs to one directory slot.
	n.mu.Lock()
	select {
	case <-done:
		n.mu.Unlock()
		v.mu.RUnlock()
		return nil, contextError(ctx, "OpenDir", path, ctx.Err())
	default:
	}
	var scratch [16]memoryDirEntry
	snapshot := scratch[:0]
	if count := len(n.children); count > len(scratch) {
		records, ok := allocateSlice[memoryDirEntry](count)
		if !ok {
			n.mu.Unlock()
			v.mu.RUnlock()
			return nil, snapshotTooLarge(path)
		}
		snapshot = records[:0]
	}
	for name, child := range n.children {
		snapshot = append(snapshot, memoryDirEntry{name: name, node: child})
	}
	captureMemoryInfo(snapshot, done)
	n.mu.Unlock()
	v.mu.RUnlock()

	// Child locks may have delayed the capture. Avoid sorting and expanding
	// a canceled snapshot, and call context methods only after unlocking.
	select {
	case <-done:
		return nil, contextError(ctx, "OpenDir", path, ctx.Err())
	default:
	}
	slices.SortFunc(snapshot, func(a, b memoryDirEntry) int {
		return strings.Compare(a.name.String(), b.name.String())
	})
	entries, ok := allocateSlice[Entry](len(snapshot))
	if !ok {
		return nil, snapshotTooLarge(path)
	}
	for i, child := range snapshot {
		entries[i] = Entry{Name: child.name, Info: child.info.publicInfo()}
	}
	return entries, nil
}

func (v *memoryFS) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.root == nil {
		return ErrClosed
	}
	v.root = nil
	return nil
}
