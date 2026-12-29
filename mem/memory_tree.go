package mem

import (
	"io/fs"
	"sync"
	"time"

	"github.com/asciimoth/gofs"
)

// @ ensures view != nil && view.viewState()

// NewMemory returns an independent, empty, volatile filesystem. File reads
// see completed writes across handles. Directory cursors snapshot names and
// metadata at open and enumerate by ascending raw name bytes. Principal
// identities are unknown. Modification times are unknown until explicitly
// set, then retained at nanosecond precision until set again. OpenDir uses
// memory proportional to the whole directory, even for a one-entry read.
// Retaining a partial batch keeps only that batch's entries alive.
//
// All views act as the same owner. The root directory has permissions 0700
// as do new directories. Files default to 0600. Links store arbitrary bytes
// and default to 0777 (0700 with OwnerOnly). Directory search, listing and
// namespace changes require owner execute, read and write respectively.
// Explicit permissions apply to subsequent opens. A creating handle keeps
// its access. Explicit principal assignment is unsupported.
func NewMemory() (view gofs.FS) {
	v := &memoryFS{mu: new(sync.RWMutex), root: &memoryNode{
		kind: gofs.KindDirectory, mode: fs.ModeDir | 0700,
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
	children map[gofs.Name]*memoryNode
	order    *memoryNameOrder
}

type memoryStamp struct {
	modTime time.Time
	known   bool
}

type memoryNode struct {
	target gofs.LinkTarget
	stamp  memoryStamp
	kind   gofs.Kind
	mode   gofs.Mode
	dir    *memoryDirectory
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
		return nil, gofs.ErrExist
	case node.kind == gofs.KindDirectory:
		return nil, gofs.ErrIsDir
	case node.kind == gofs.KindSymlink:
		return nil, gofs.ErrSymlink
	case node.kind != gofs.KindFile:
		return nil, gofs.ErrNotSupported
	case opts.read && node.mode&0400 == 0, opts.write && node.mode&0200 == 0:
		return nil, gofs.ErrPermission
	}
	if opts.truncate {
		node.data = nil
	}
	return node, nil
}
