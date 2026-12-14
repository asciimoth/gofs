package gofs

import (
	"context"
	"strings"
)

/*@ import "io" @*/

type memoryOpen struct {
	read, write, create, mustCreate, truncate, principal bool
	perm                                                 OptionalMode
}

type memoryInfo struct {
	stamp memoryStamp
	size  int
	mode  Mode
	kind  Kind
}

// @ preserves 0 < r && r <= 1 && acc(&n.kind, r) && acc(&n.mode, r) && acc(&n.stamp, r)
// @ preserves 0 < d && d <= 1 && acc(&n.data, d)
// @ ensures n.kind == old(n.kind) && n.data === old(n.data)
// @ ensures result.stamp == n.stamp
// @ ensures result.kind == n.kind && result.mode == n.mode && result.size == len(n.data)
func (n *memoryNode) info( /*@ ghost r perm, ghost d perm @*/ ) (result memoryInfo) {
	return memoryInfo{stamp: n.stamp, kind: n.kind, mode: n.mode, size: len(n.data)}
}

// @ ensures result.Kind == i.kind && result.ModeKnown && result.Mode == i.mode
// @ ensures result.ModTimeKnown == i.stamp.known && result.ModTime == i.stamp.modTime
// @ ensures result.SizeKnown == (i.kind == KindFile) && result.Size == int64(i.size)
// @ ensures !result.Owner.Set && !result.Group.Set
func (i memoryInfo) publicInfo() (result Info) {
	return Info{ModTime: i.stamp.modTime, ModTimeKnown: i.stamp.known, Kind: i.kind, Mode: i.mode, ModeKnown: true, Size: int64(i.size), SizeKnown: i.kind == KindFile}
}

// lockPath validates the operands and returns Done with lock held on success.
// Context methods can run caller code. Capture Done before taking the lock
// and retrieve the cancellation cause after releasing it.
//
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q) && memorySentinels()
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0 && v.locked(write, nodes, r) && (unfolding v.locked(write, nodes, r) in v.root != nil)
func (v *memoryFS) lockPath(ctx context.Context, op string, path Path, write bool /*@ , ghost q perm @*/) (done memorySignal, err error /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if nilContext(ctx) {
		return nil, ErrInvalidOptions /*@ , nodes, r @*/
	}
	// @ goStringLength(path.value)
	if !path.IsValid() {
		return nil, ErrInvalidPath /*@ , nodes, r @*/
	}
	done = ctx.Done()
	err /*@ , nodes, r @*/ = v.lockLiveTree(ctx, op, path, write, done /*@ , q @*/)
	return done, err /*@ , nodes, r @*/
}

// @ requires ctx != nil && 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q) && memorySentinels()
// @ ensures err == nil ==> v.locked(write, nodes, r) && (unfolding v.locked(write, nodes, r) in v.root != nil)
func (v *memoryFS) lockLiveTree(ctx context.Context, op string, path Path, write bool, done memorySignal /*@ , ghost q perm @*/) (err error /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	/*@ nodes, r = @*/
	v.lockTree(write /*@ , q @*/)
	// @ unfold v.locked(write, nodes, r)
	if v.root == nil {
		// @ fold v.locked(write, nodes, r)
		v.unlockTree(write /*@ , q, nodes, r @*/)
		return ErrClosed /*@ , nodes, r @*/
	}
	// @ fold v.locked(write, nodes, r)
	if doneReady(done) {
		v.unlockTree(write /*@ , q, nodes, r @*/)
		return contextError(ctx, op, path, ctx.Err()) /*@ , nodes, r @*/
	}
	return nil /*@ , nodes, r @*/
}

// lookup returns the selected node, or its parent and a vacant final slot.
// The caller keeps the tree locked through any subsequent insertion.
//
// @ requires memorySentinels() && 0 < r && r <= 1 && acc(&v.root, r) && v.root elem nodes
// @ preserves acc(forest(nodes), r)
// @ ensures acc(&v.root, r) && v.root == old(v.root)
// @ ensures err == nil && path.value == "/" ==> node != nil && parent == nil
// @ ensures err == nil && node != nil ==> node elem nodes
// @ ensures err == nil && parent != nil ==> parent elem nodes
// @ ensures err == nil && node == nil ==> parent != nil && parent elem nodes
func (v *memoryFS) lookup(path Path /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (node, parent *memoryNode, leaf Name, err error) {
	node = v.root
	// Stop at the first failing directory without copying the remaining names.
	// @ unfold acc(forest(nodes), r)
	// @ invariant path.value == "/" ==> rest == "" && node != nil && parent == nil
	// @ invariant node != nil ==> node elem nodes
	// @ invariant parent != nil ==> parent elem nodes
	// @ invariant node == nil ==> parent != nil && parent elem nodes
	// @ invariant !(nil elem nodes)
	// @ invariant forall n *memoryNode :: { record(n) } n elem nodes ==> acc(record(n), r)
	// @ invariant forall n *memoryNode :: { n elem nodes } n elem nodes ==> linked(n, nodes)
	for rest := strings.TrimPrefix(path.String(), "/"); rest != ""; {
		if node == nil {
			// @ fold acc(forest(nodes), r)
			return nil, nil, Name{}, ErrNotExist
		}
		// @ assert linked(node, nodes)
		// @ unfold acc(record(node), r)
		if err := node.directoryError( /*@ r/2 @*/ ); err != nil {
			// @ fold acc(record(node), r)
			// @ fold acc(forest(nodes), r)
			return nil, nil, Name{}, err
		}
		if node.mode&0100 == 0 {
			// @ fold acc(record(node), r)
			// @ fold acc(forest(nodes), r)
			return nil, nil, Name{}, ErrPermission
		}
		component, tail, _ := strings.Cut(rest, "/")
		parent, leaf = node, Name{component: component}
		node = nil
		if parent.dir != nil {
			node = parent.dir.children[leaf]
		}
		// @ fold acc(record(parent), r)
		rest = tail
	}
	// @ fold acc(forest(nodes), r)
	return node, parent, leaf, nil
}

// @ preserves 0 < r && r <= 1 && acc(&n.kind, r)
// @ requires ErrSymlink != nil && ErrNotDir != nil
// @ ensures n.kind == old(n.kind)
// @ ensures (err == nil) == (n.kind == KindDirectory)
func (n *memoryNode) directoryError( /*@ ghost r perm @*/ ) (err error) {
	switch {
	case n.kind == KindSymlink:
		return ErrSymlink
	case n.kind != KindDirectory:
		return ErrNotDir
	default:
		return nil
	}
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err == nil ==> node != nil && ErrClosed != nil && ErrPermission != nil
// @ ensures err == nil ==> acc(node.mu.LockP(fileBytes{node}), _) && isComparable(io.EOF)
// @ ensures acc(v.viewState(), q)
func (v *memoryFS) selectFile(ctx context.Context, path Path, opts memoryOpen /*@ , ghost q perm @*/) (node *memoryNode, err error) {
	// Selection of an existing file does not change the namespace. In
	// particular, a truncating open may have to wait for that file's lock.
	done, err /*@ , nodes, r @*/ := v.lockPath(ctx, "Open", path, false /*@ , q @*/)
	if err != nil {
		return nil, err
	}
	// @ ghost var updated set[*memoryNode]
	node, err /*@ , updated @*/ = v.selectFileLocked(path, opts, done, false /*@ , nodes, r @*/)
	v.unlockTree(false /*@ , q, updated, r @*/)
	if node == nil && err == nil {
		// Only a vacant final slot requires an exclusive namespace lock.
		// Recheck the view, cancellation and the slot after taking it.
		err /*@ , nodes, r @*/ = v.lockLiveTree(ctx, "Open", path, true, done /*@ , q @*/)
		if err != nil {
			return nil, err
		}
		node, err /*@ , updated @*/ = v.selectFileLocked(path, opts, done, true /*@ , nodes, r @*/)
		v.unlockTree(true /*@ , q, updated, r @*/)
	}
	if err == context.Canceled {
		return nil, contextError(ctx, "Open", path, ctx.Err())
	}
	return node, err
}

// @ requires memorySentinels() && v.locked(write, nodes, r) && (unfolding v.locked(write, nodes, r) in v.root != nil)
// @ ensures v.locked(write, updated, r)
// @ ensures err == nil && selected != nil ==> acc(selected.mu.LockP(fileBytes{selected}), _)
// @ ensures err == nil && selected == nil ==> !write && opts.create
// @ ensures err != nil ==> selected == nil && updated == nodes
func (v *memoryFS) selectFileLocked(path Path, opts memoryOpen, done memorySignal, write bool /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (selected *memoryNode, err error /*@ , ghost updated set[*memoryNode] @*/) {
	// @ unfold v.locked(write, nodes, r)
	node, parent, name, err := v.lookup(path /*@ , nodes, r @*/)
	if err != nil {
		// @ fold v.locked(write, nodes, r)
		return nil, err /*@ , nodes @*/
	}
	if node != nil {
		// @ unfold acc(forest(nodes), r)
		// @ unfold acc(record(node), r)
		selected, err = node.selectExisting(opts, done /*@ , r/2 @*/)
		// @ fold acc(record(node), r)
		// @ fold acc(forest(nodes), r)
		// @ fold v.locked(write, nodes, r)
		return selected, err /*@ , nodes @*/
	}
	// @ fold v.locked(write, nodes, r)
	if !opts.create {
		return nil, ErrNotExist /*@ , nodes @*/
	}
	if !v.canChange(parent /*@ , write, nodes, r @*/) {
		return nil, ErrPermission /*@ , nodes @*/
	}
	if opts.principal {
		return nil, ErrNotSupported /*@ , nodes @*/
	}
	if !write {
		return nil, nil /*@ , nodes @*/
	}
	mode := Mode(0600)
	if opts.perm.Set {
		mode = opts.perm.Value
	}
	// Keep only the leaf bytes. The name from lookup borrows the full path's storage.
	name, err = copyMemoryName(name)
	if err != nil {
		return nil, err /*@ , nodes @*/
	}
	node = &memoryNode{kind: KindFile, mode: mode}
	// @ fold buffer(node.data)
	// @ fold fileBytes{node}()
	// @ node.mu.SetInv(fileBytes{node})
	// Lookup and copying a long leaf can take time. Check before publishing
	// the new node, while the final slot is still reserved by the write lock.
	if doneReady(done) {
		return nil, context.Canceled /*@ , nodes @*/
	}
	// @ unfold v.locked(true, nodes, r)
	// @ fold scan(node)
	// @ fold scanAccess(node, true)
	// @ fold record(node)
	// @ addRecord(nodes, node)
	// @ updated = nodes union set[*memoryNode]{node}
	// @ fold v.locked(true, updated, r)
	v.put(parent, name, node /*@ , updated @*/)
	return node, nil /*@ , updated @*/
}

// @ requires parent elem nodes && node elem nodes
// @ preserves v.locked(true, nodes, 1/1)
func (v *memoryFS) put(parent *memoryNode, name Name, node *memoryNode /*@ , ghost nodes set[*memoryNode] @*/) {
	// @ unfold v.locked(true, nodes, 1/1)
	// @ unfold forest(nodes)
	// @ unfold record(parent)
	// @ unfold scanAccess(parent, true)
	// @ unfold scan(parent)
	if parent.dir == nil {
		parent.dir = &memoryDirectory{children: make(map[Name]*memoryNode)}
	}
	parent.dir.children[name] = node
	// Detach the old order even if a concurrent scan is still sorting it.
	parent.dir.order = nil
	// @ assert parent.dir.children[name] == node && parent.dir.order == nil
	// @ fold scan(parent)
	// @ fold scanAccess(parent, true)
	// @ fold record(parent)
	// @ fold forest(nodes)
	// @ fold v.locked(true, nodes, 1/1)
}

// @ requires memorySentinels() && 0 < r && r <= 1
// @ preserves acc(&node.kind, r) && acc(&node.mode, r)
// @ requires node.kind == KindFile ==> acc(node.mu.LockP(fileBytes{node}), _)
// @ ensures node.kind == old(node.kind) && node.mode == old(node.mode)
// @ ensures node.kind == KindFile ==> acc(node.mu.LockP(fileBytes{node}), _)
// @ ensures err == nil ==> selected == node && acc(selected.mu.LockP(fileBytes{selected}), _)
// @ ensures err != nil ==> selected == nil
func (node *memoryNode) selectExisting(opts memoryOpen, done memorySignal /*@ , ghost r perm @*/) (selected *memoryNode, err error) {
	if opts.truncate && !opts.mustCreate && node.kind == KindFile {
		node.mu.Lock( /*@ fileBytes{node} @*/ )
		defer node.mu.Unlock( /*@ fileBytes{node} @*/ )
		// Truncation can wait for an ongoing write after lookup.
		if doneReady(done) {
			return nil, context.Canceled
		}
		// @ unfold fileBytes{node}()
		selected, err = node.openExisting(opts /*@ , r @*/)
		// @ if err == nil { fold buffer(node.data) }
		// @ fold fileBytes{node}()
	} else {
		selected, err = node.openExisting(opts /*@ , r @*/)
	}
	return selected, err
}

// @ requires ErrNameTooLong != nil
// @ ensures err == nil ==> result == name
// @ ensures err != nil ==> result == Name{}
func copyMemoryName(name Name) (result Name, err error) {
	var leaf strings.Builder // @ addressable: leaf
	if !reserveString(&leaf, len(name.component)) {
		return Name{}, ErrNameTooLong
	}
	leaf.WriteString(name.component)
	return Name{component: leaf.String()}, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err != nil ==> result == Info{}
// @ ensures err == nil ==> KindFile <= result.Kind && result.Kind <= KindOther
// @ ensures result.SizeKnown ==> result.Kind == KindFile && result.Size >= 0
func (v *memoryFS) Lstat(ctx context.Context, path Path /*@ , ghost q perm @*/) (result Info, err error) {
	done, err /*@ , nodes, r @*/ := v.lockPath(ctx, "Lstat", path, false /*@ , q @*/)
	if err != nil {
		return Info{}, err
	}
	info, err := v.statLocked(path /*@ , nodes, r @*/)
	v.unlockTree(false /*@ , q, nodes, r @*/)
	if err != nil {
		return Info{}, err
	}
	if doneReady(done) {
		return Info{}, contextError(ctx, "Lstat", path, ctx.Err())
	}
	return info.publicInfo(), nil
}

// statLocked samples the metadata while the namespace read lock pins the name.
//
// @ requires memorySentinels() && v.locked(false, nodes, r) && (unfolding v.locked(false, nodes, r) in v.root != nil)
// @ ensures v.locked(false, nodes, r)
// @ ensures err == nil ==> KindFile <= result.kind && result.kind <= KindSymlink && result.size >= 0
func (v *memoryFS) statLocked(path Path /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (result memoryInfo, err error) {
	// @ unfold v.locked(false, nodes, r)
	n, _, _, err := v.lookup(path /*@ , nodes, r @*/)
	if err != nil {
		// @ fold v.locked(false, nodes, r)
		return memoryInfo{}, err
	}
	if n == nil {
		// @ fold v.locked(false, nodes, r)
		return memoryInfo{}, ErrNotExist
	}
	// @ unfold acc(forest(nodes), r)
	// @ unfold acc(record(n), r)
	var info memoryInfo
	if n.kind == KindFile {
		/*@ d := @*/
		n.mu.RLock( /*@ fileBytes{n} @*/ )
		// @ unfold acc(fileBytes{n}(), d)
		info = n.info( /*@ r/2, d @*/ )
		// @ fold acc(fileBytes{n}(), d)
		n.mu.RUnlock( /*@ fileBytes{n}, d @*/ )
	} else {
		info = n.info( /*@ r/2, r @*/ )
	}
	// @ fold acc(record(n), r)
	// @ fold acc(forest(nodes), r)
	// @ fold v.locked(false, nodes, r)
	return info, nil
}

// @ requires memorySentinels() && v.locked(false, nodes, r) && (unfolding v.locked(false, nodes, r) in v.root != nil)
// @ ensures v.locked(false, nodes, r)
// @ ensures err == nil ==> n != nil && n elem nodes
// @ ensures err == nil ==> (unfolding v.locked(false, nodes, r) in unfolding acc(forest(nodes), r) in unfolding acc(record(n), r) in n.kind == KindDirectory)
func (v *memoryFS) directory(path Path /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (n *memoryNode, err error) {
	// @ unfold v.locked(false, nodes, r)
	n, _, _, err = v.lookup(path /*@ , nodes, r @*/)
	if err != nil {
		// @ fold v.locked(false, nodes, r)
		return nil, err
	}
	if n == nil {
		// @ fold v.locked(false, nodes, r)
		return nil, ErrNotExist
	}
	// @ unfold acc(forest(nodes), r)
	// @ unfold acc(record(n), r)
	err = n.directoryError( /*@ r/2 @*/ )
	// @ fold acc(record(n), r)
	// @ fold acc(forest(nodes), r)
	// @ fold v.locked(false, nodes, r)
	return n, err
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err == nil ==> child != nil && child.viewState()
// @ ensures err != nil ==> child == nil
// @ ensures acc(v.viewState(), q)
func (v *memoryFS) Sub(ctx context.Context, path Path /*@ , ghost q perm @*/) (child FS, err error) {
	// @ ghost var nodes set[*memoryNode]
	// @ ghost var r perm
	_, err /*@ , nodes, r @*/ = v.lockPath(ctx, "Sub", path, false /*@ , q @*/)
	if err != nil {
		return nil, err
	}
	defer v.unlockTree(false /*@ , q, nodes, r @*/)
	n, err := v.directory(path /*@ , nodes, r @*/)
	if err != nil {
		return nil, err
	}
	// @ unfold acc(v.viewState(), q)
	sub := &memoryFS{mu: v.mu, root: n}
	// @ registerSub(v, sub, v.mu, q, r, nodes)
	child = sub
	// @ fold acc(v.viewState(), q)
	// @ fold child.viewState()
	return child, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
func (v *memoryFS) Close( /*@ ghost q perm @*/ ) error {
	/*@ nodes, r := @*/ v.lockTree(true /*@ , q @*/)
	defer v.unlockTree(true /*@ , q, nodes, r @*/)
	// @ unfold v.locked(true, nodes, r)
	if v.root == nil {
		// @ fold v.locked(true, nodes, r)
		return ErrClosed
	}
	v.root = nil
	// @ fold v.locked(true, nodes, r)
	return nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q) && v.locked(write, nodes, r)
func (v *memoryFS) lockTree(write bool /*@ , ghost q perm @*/) /*@ (ghost nodes set[*memoryNode], ghost r perm) @*/ {
	// @ unfold acc(v.viewState(), q)
	if write {
		v.mu.Lock( /*@ region{v.mu} @*/ )
		// @ r = 1/1
	} else {
		/*@ r = @*/ v.mu.RLock( /*@ region{v.mu} @*/ )
	}
	// @ nodes = takeTree(v, v.mu, write, q, r)
	// @ fold acc(v.viewState(), q)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q) && v.locked(write, nodes, r)
// @ ensures acc(v.viewState(), q)
func (v *memoryFS) unlockTree(write bool /*@ , ghost q perm, ghost nodes set[*memoryNode], ghost r perm @*/) {
	// @ unfold acc(v.viewState(), q)
	// @ giveTree(v, v.mu, write, q, r, nodes)
	if write {
		v.mu.Unlock( /*@ region{v.mu} @*/ )
	} else {
		v.mu.RUnlock( /*@ region{v.mu}, r @*/ )
	}
	// @ fold acc(v.viewState(), q)
}

// Traversal already checked search permission on the parent.
// @ requires parent elem nodes
// @ preserves v.locked(write, nodes, r)
func (v *memoryFS) canChange(parent *memoryNode /*@ , ghost write bool, ghost nodes set[*memoryNode], ghost r perm @*/) bool {
	// @ unfold v.locked(write, nodes, r)
	// @ unfold acc(forest(nodes), r)
	// @ unfold acc(record(parent), r)
	allowed := parent.mode&0200 != 0
	// @ fold acc(record(parent), r)
	// @ fold acc(forest(nodes), r)
	// @ fold v.locked(write, nodes, r)
	return allowed
}
