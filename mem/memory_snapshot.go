package mem

import (
	"context"
	"errors"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

const inlineSnapshotSize = 16

type memoryDirEntry struct {
	name gofs.Name
	node *memoryNode
	info memoryInfo
	// @ ghost readPerm perm
}

// @ ensures err != nil
func snapshotTooLarge(path gofs.Path) (err error) {
	return &gofs.OpError{Op: "OpenDir", Path: path, Effect: gofs.EffectNone, Err: errors.New("directory snapshot exceeds addressable memory")}
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err == nil ==> entryBuffer(entries) && len(entries) <= maxMemoryLen && memorySentinels()
func (v *memoryFS) directorySnapshot(ctx context.Context, path gofs.Path /*@ , ghost q perm @*/) (entries []gofs.Entry, err error) {
	done, err /*@ , nodes, r @*/ := v.lockPath(ctx, "OpenDir", path, false /*@ , q @*/)
	if err != nil {
		return nil, err
	}
	n, err := v.directory(path /*@ , nodes, r @*/)
	if err != nil {
		v.unlockTree(false /*@ , q, nodes, r @*/)
		return nil, err
	}
	// @ unfold v.locked(false, nodes, r)
	// @ unfold acc(forest(nodes), r)
	// @ assert linked(n, nodes)
	// @ unfold acc(record(n), r)
	// @ assert n.dir != nil ==> forall k Name :: { n.dir.children[k] } k elem domain(n.dir.children) ==> n.dir.children[k] != nil && n.dir.children[k] elem nodes
	if n.mode&0400 == 0 {
		// @ fold acc(record(n), r)
		// @ fold acc(forest(nodes), r)
		// @ fold v.locked(false, nodes, r)
		v.unlockTree(false /*@ , q, nodes, r @*/)
		// @ fold entryBuffer(nil)
		return nil, gofs.ErrPermission
	}
	if n.dir == nil || len(n.dir.children) == 0 {
		// @ fold acc(record(n), r)
		// @ fold acc(forest(nodes), r)
		// @ fold v.locked(false, nodes, r)
		v.unlockTree(false /*@ , q, nodes, r @*/)
		// @ fold entryBuffer(nil)
		return nil, nil
	}
	// Serialize captures so scans cannot acquire file locks in different orders.
	// Each file belongs to one directory slot.
	// @ unfold acc(scanAccess(n, false), r)
	n.mu.Lock( /*@ readScan{n} @*/ )
	// @ fold acc(scanAccess(n, false), r)
	if fssupport.DoneReady(done) {
		n.mu.Unlock( /*@ readScan{n} @*/ )
		// @ fold acc(record(n), r)
		// @ fold acc(forest(nodes), r)
		// @ fold v.locked(false, nodes, r)
		v.unlockTree(false /*@ , q, nodes, r @*/)
		return nil, backend.ContextError(ctx, "OpenDir", path, ctx.Err())
	}
	// @ mapLength(n.dir.children, r/4)
	count := len(n.dir.children)
	scratch := make([]memoryDirEntry, inlineSnapshotSize)
	var snapshot []memoryDirEntry
	if count > len(scratch) {
		records, ok := allocateRecords(count)
		if !ok {
			n.mu.Unlock( /*@ readScan{n} @*/ )
			// @ fold acc(record(n), r)
			// @ fold acc(forest(nodes), r)
			// @ fold v.locked(false, nodes, r)
			v.unlockTree(false /*@ , q, nodes, r @*/)
			return nil, snapshotTooLarge(path)
		}
		snapshot = records
	} else {
		snapshot = scratch[:count]
	}
	// @ unfold readScan{n}()
	// @ unfold scan(n)
	var cache *memoryNameOrder
	ordered := false
	if count > inlineSnapshotSize {
		if n.dir.order == nil {
			n.dir.order = new(memoryNameOrder)
		}
		cache = n.dir.order
		ordered = fillOrderedSnapshot(n.dir.children, snapshot, cache.load() /*@ , nodes @*/)
	}
	if !ordered {
		fillSnapshot(n.dir.children, snapshot /*@ , nodes @*/)
	}
	// @ fold scan(n)
	// @ fold readScan{n}()
	// @ fold acc(record(n), r)
	// @ fold acc(forest(nodes), r)
	captureMemoryInfo(snapshot, done /*@ , n, nodes, r/2 @*/)
	n.mu.Unlock( /*@ readScan{n} @*/ )
	// @ fold v.locked(false, nodes, r)
	v.unlockTree(false /*@ , q, nodes, r @*/)

	// Child locks may have delayed the capture. Check after unlocking.
	if fssupport.DoneReady(done) {
		return nil, backend.ContextError(ctx, "OpenDir", path, ctx.Err())
	}
	indexScratch := make([]int, inlineSnapshotSize)
	var order []int
	if !ordered {
		order = snapshotOrder(snapshot, indexScratch, cache)
	}
	entries, ok := allocateEntries(len(snapshot))
	if !ok {
		return nil, snapshotTooLarge(path)
	}
	// @ invariant 0 <= i && i <= len(snapshot) && acc(snapshot)
	// @ invariant !ordered ==> len(order) == len(snapshot) && acc(order)
	// @ invariant !ordered ==> forall j int :: { order[j] } 0 <= j && j < len(order) ==> 0 <= order[j] && order[j] < len(snapshot)
	// @ invariant forall j int :: { &entries[j] } i <= j && j < len(entries) ==> acc(&entries[j])
	// @ invariant forall j int :: { &entries[j] } 0 <= j && j < i ==> ownedEntry(&entries[j])
	for i := 0; i < len(snapshot); i++ {
		index := i
		if !ordered {
			index = order[i]
		}
		child := snapshot[index]
		entries[i] = gofs.Entry{Name: child.name, Info: child.info.publicInfo()}
		// @ fold ownedEntry(&entries[i])
	}
	// @ fold entryBuffer(entries)
	return entries, nil
}

// @ requires len(snapshot) <= maxMemoryLen && acc(children, 1/2) && len(children) == len(snapshot) && acc(snapshot)
// @ requires uniqueChildren(children)
// @ requires forall k Name :: { children[k] } k elem domain(children) ==> children[k] != nil && children[k] elem nodes
// @ ensures acc(children, 1/2) && uniqueChildren(children) && prepared(snapshot, nodes)
func fillSnapshot(children map[gofs.Name]*memoryNode, snapshot []memoryDirEntry /*@ , ghost nodes set[*memoryNode] @*/) {
	i := 0
	// @ invariant acc(children, 1/2) && acc(snapshot) && i == len(visited) && i <= len(snapshot) && len(children) == len(snapshot)
	// @ invariant uniqueChildren(children)
	// @ invariant forall k Name :: { children[k] } k elem domain(children) ==> children[k] != nil && children[k] elem nodes
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].node != nil && snapshot[j].node elem nodes
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].name elem domain(children) && snapshot[j].node == children[snapshot[j].name]
	// @ invariant forall j, k int :: { &snapshot[j], &snapshot[k] } 0 <= j && j < k && k < i ==> snapshot[j].name != snapshot[k].name
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].name elem visited
	for name, child := range children /*@ with visited @*/ {
		// @ assert child == children[name] && name elem domain(children)
		// @ assert child != nil && child elem nodes
		snapshot[i] = memoryDirEntry{name: name, node: child}
		// @ assert snapshot[i].node == child
		i++
	}
	// @ assert i == len(snapshot)
	// @ fold prepared(snapshot, nodes)
}

// Use the cached names only for ordering. Resolve each child in the locked
// map and sample its current metadata just as for a first scan.
//
// @ requires len(snapshot) <= maxMemoryLen && acc(children, 1/2) && len(children) == len(snapshot) && acc(snapshot)
// @ requires uniqueChildren(children)
// @ requires forall k Name :: { children[k] } k elem domain(children) ==> children[k] != nil && children[k] elem nodes
// @ requires acc(names, 1/2)
// @ requires forall j, k int :: { &names[j], &names[k] } 0 <= j && j < k && k < len(names) ==> names[j] != names[k]
// @ ensures acc(children, 1/2) && uniqueChildren(children) && (ordered ? prepared(snapshot, nodes) : acc(snapshot))
func fillOrderedSnapshot(children map[gofs.Name]*memoryNode, snapshot []memoryDirEntry, names []gofs.Name /*@ , ghost nodes set[*memoryNode] @*/) (ordered bool) {
	if len(names) != len(snapshot) {
		return false
	}
	// @ invariant acc(children, 1/2) && acc(snapshot) && acc(names, 1/2) && 0 <= i && i <= len(snapshot)
	// @ invariant uniqueChildren(children)
	// @ invariant forall k Name :: { children[k] } k elem domain(children) ==> children[k] != nil && children[k] elem nodes
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].node != nil && snapshot[j].node elem nodes
	// @ invariant forall j, k int :: { &names[j], &names[k] } 0 <= j && j < k && k < len(names) ==> names[j] != names[k]
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].name == names[j]
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> snapshot[j].name elem domain(children) && snapshot[j].node == children[snapshot[j].name]
	for i := 0; i < len(snapshot); i++ {
		name := names[i]
		child, ok := children[name]
		if !ok {
			return false
		}
		// @ assert name elem domain(children) && child == children[name]
		snapshot[i].name = name
		snapshot[i].node = child
		// @ assert snapshot[i].name == name && snapshot[i].node == child
	}
	// @ fold prepared(snapshot, nodes)
	return true
}

// captureMemoryInfo freezes each size as it is sampled. The samples describe
// one instant when the last file lock is acquired. On cancellation, release
// the captured prefix before trying another file.
//
// @ preserves dir != nil && dir.mu.UnlockP(readScan{dir})
// @ requires 0 < r && r < 1 && acc(forest(nodes), r) && prepared(snapshot, nodes) && len(snapshot) <= maxMemoryLen
// @ ensures acc(forest(nodes), r) && acc(snapshot)
func captureMemoryInfo(snapshot []memoryDirEntry, done memorySignal /*@ , ghost dir *memoryNode, ghost nodes set[*memoryNode], ghost r perm @*/) {
	// @ unfold prepared(snapshot, nodes)
	// @ ghost held := set[*memoryNode]{}
	count := 0
	canceled := false
	// @ unfold acc(forest(nodes), r)
	// @ invariant 0 <= count && count <= len(snapshot)
	// @ invariant forall n *memoryNode :: { record(n) } n elem nodes ==> acc(record(n), r)
	// @ invariant forall n *memoryNode :: { n elem nodes } n elem nodes ==> linked(n, nodes)
	// @ invariant forall i int :: { &snapshot[i] } 0 <= i && i < count ==> captured(&snapshot[i])
	// @ invariant forall i int :: { &snapshot[i] } 0 <= i && i < count ==> (capturedNode(&snapshot[i]) != nil ==> capturedNode(&snapshot[i]) elem held)
	// @ invariant forall i int :: { &snapshot[i] } count <= i && i < len(snapshot) ==> acc(&snapshot[i])
	// @ invariant forall i int :: { &snapshot[i] } count <= i && i < len(snapshot) ==> snapshot[i].node != nil && snapshot[i].node elem nodes
	// @ invariant forall i, j int :: { &snapshot[i], &snapshot[j] } count <= i && i < j && j < len(snapshot) ==> snapshot[i].node != snapshot[j].node
	// @ invariant forall i int :: { &snapshot[i] } count <= i && i < len(snapshot) ==> !(snapshot[i].node elem held)
	for count < len(snapshot) && !canceled {
		if fssupport.DoneReady(done) {
			canceled = true
		} else {
			// @ assert count < len(snapshot)
			// @ assert acc(&snapshot[count])
			e := &snapshot[count]
			child := e.node
			// @ unfold acc(record(child), r)
			if child.kind == gofs.KindFile {
				// @ assert validWait(memoryWait{target: child, tree: true, scan: dir, files: held})
				/*@ d := @*/
				child.mu.RLock( /*@ fileBytes{child} @*/ )
				// @ held = held union set[*memoryNode]{child}
				// @ e.readPerm = d
				// @ unfold acc(fileBytes{child}(), d)
				e.info = child.info( /*@ r/2, d @*/ )
				// @ fold acc(fileBytes{child}(), d)
			} else {
				e.info = child.info( /*@ r/2, r @*/ )
				e.node = nil
			}
			// @ fold captured(e)
			// @ assert capturedNode(e) == nil || capturedNode(e) elem held
			// @ fold acc(record(child), r)
			count++
		}
	}
	// @ fold acc(forest(nodes), r)
	// @ invariant 0 <= i && i <= count && count <= len(snapshot)
	// @ invariant forall j int :: { &snapshot[j] } i <= j && j < count ==> captured(&snapshot[j])
	// @ invariant forall j int :: { &snapshot[j] } 0 <= j && j < i ==> acc(&snapshot[j])
	for i := 0; i < count; i++ {
		// @ unfold captured(&snapshot[i])
		child := snapshot[i].node
		if child != nil {
			child.mu.RUnlock( /*@ fileBytes{child}, snapshot[i].readPerm @*/ )
		}
		snapshot[i].node = nil
	}
}
