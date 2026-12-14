package gofs

import (
	"io/fs"
	"sync"
)

// @ ensures view != nil && view.viewState()

// NewMemory returns an independent, empty, volatile filesystem. File reads
// see completed writes across handles. Directory cursors snapshot names and
// metadata at open and enumerate by ascending raw name bytes. Modification
// times and principal identities are unknown. OpenDir uses memory proportional
// to the entire directory, even if the caller only reads one entry.
// Retaining a partial batch keeps only that batch's entries alive.
//
// All views act as the same owner. The root directory has permissions 0700
// and files default to 0600. Explicit permission bits apply to subsequent
// opens. Explicit principal assignment is unsupported. A creating handle
// retains its requested access.
func NewMemory() (view FS) {
	v := &memoryFS{mu: new(sync.RWMutex), root: &memoryNode{
		kind: KindDirectory, mode: fs.ModeDir | 0700,
	}}
	// @ establishMemorySentinels()
	// @ startRegion(v)
	// @ v.mu.SetInv(region{v.mu})
	view = v
	// @ fold view.viewState()
	return view
}

type memoryFS struct {
	// Views share the namespace lock, which protects roots and child maps.
	mu   *sync.RWMutex
	root *memoryNode
}

// Keep the name order alongside the map so file nodes pay no cache cost.
type memoryDirectory struct {
	children map[Name]*memoryNode
	order    *memoryNameOrder
}

type memoryNode struct {
	kind Kind
	mode Mode
	dir  *memoryDirectory
	// For a file, mu protects data. For a directory, mu serializes snapshot
	// capture. Path operations acquire the namespace lock before any node lock.
	mu   sync.RWMutex
	data []byte
}

// openExisting applies the occupied-slot rule before inspecting kind or mode.
// For truncation its caller also holds the file write lock.
//
// @ requires 0 < r && r <= 1 && acc(&node.kind, r) && acc(&node.mode, r)
// @ requires opts.truncate && !opts.mustCreate && node.kind == KindFile ==> acc(&node.data)
// @ requires ErrExist != nil && ErrIsDir != nil && ErrSymlink != nil
// @ requires ErrNotSupported != nil && ErrPermission != nil
// @ ensures acc(&node.kind, r) && acc(&node.mode, r)
// @ ensures node.kind == old(node.kind) && node.mode == old(node.mode)
// @ ensures opts.truncate && !opts.mustCreate && node.kind == KindFile ==> acc(&node.data)
// @ ensures (err == nil) == (!opts.mustCreate && node.kind == KindFile && (!opts.read || node.mode & 0400 != 0) && (!opts.write || node.mode & 0200 != 0))
// @ ensures err == nil ==> selected == node
// @ ensures err != nil ==> selected == nil
// @ ensures err == nil && opts.truncate ==> len(node.data) == 0
// @ ensures err != nil && opts.truncate && !opts.mustCreate && node.kind == KindFile ==> node.data === old(node.data)
func (node *memoryNode) openExisting(opts memoryOpen /*@ , ghost r perm @*/) (selected *memoryNode, err error) {
	switch {
	case opts.mustCreate:
		return nil, ErrExist
	case node.kind == KindDirectory:
		return nil, ErrIsDir
	case node.kind == KindSymlink:
		return nil, ErrSymlink
	case node.kind != KindFile:
		return nil, ErrNotSupported
	case opts.read && node.mode&0400 == 0, opts.write && node.mode&0200 == 0:
		return nil, ErrPermission
	}
	if opts.truncate {
		node.data = nil
	}
	return node, nil
}
