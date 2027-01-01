package fsarchive

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Loading the root acquires a strong reference in one step. Close drops
// just this view's reference, even when it races with an acquisition.
type view struct {
	root atomic.Pointer[node]
	pool *pool
}

func newView(root *node, p *pool) *view {
	v := &view{pool: p}
	v.root.Store(root)
	return v
}

func (v *view) Close() error {
	if v.root.Swap(nil) == nil {
		return gofs.ErrClosed
	}
	return nil
}

func (v *view) acquire(ctx context.Context, p gofs.Path, deny bool) (*node, error) {
	if fssupport.NilContext(ctx) {
		return nil, gofs.ErrInvalidOptions
	}
	if !p.IsValid() {
		return nil, gofs.ErrInvalidPath
	}
	root := v.root.Load()
	if err := archiveAccess(root != nil, deny); err != nil {
		return nil, err
	}
	return root, nil
}

func (v *view) lookup(ctx context.Context, op string, p gofs.Path, dir, deny bool) (*node, error) {
	n, err := v.acquire(ctx, p, deny)
	if err != nil {
		return nil, err
	}
	rest := strings.TrimPrefix(p.String(), "/")
	for {
		if err := ctx.Err(); err != nil {
			return nil, backend.ContextError(ctx, op, p, err)
		}
		if rest == "" && !dir {
			return n, nil
		}
		if n.info.IsSymlink() {
			return nil, gofs.ErrSymlink
		}
		if !n.info.IsDir() {
			return nil, gofs.ErrNotDir
		}
		if rest == "" {
			return n, nil
		}
		part, next, _ := strings.Cut(rest, "/")
		n, rest = n.children[part], next
		if n == nil {
			return nil, gofs.ErrNotExist
		}
	}
}

func (v *view) Sub(ctx context.Context, p gofs.Path) (gofs.FS, error) {
	n, err := v.lookup(ctx, "Sub", p, true, false)
	if err != nil {
		return nil, err
	}
	return newView(n, v.pool), nil
}

func (v *view) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	n, err := v.lookup(ctx, "Lstat", p, false, false)
	if err != nil {
		return gofs.Info{}, err
	}
	return n.info, nil
}

func (v *view) Readlink(ctx context.Context, p gofs.Path) (gofs.LinkTarget, error) {
	n, err := v.lookup(ctx, "Readlink", p, false, false)
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	if !n.info.IsSymlink() {
		return gofs.LinkTarget{}, gofs.ErrNotSymlink
	}
	return gofs.NewLinkTarget(n.target), nil
}

func (v *view) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	n, err := v.lookup(ctx, "OpenDir", p, true, false)
	if err != nil {
		return nil, err
	}
	entries, ok := fssupport.AllocateSlice[gofs.Entry](len(n.children))
	if !ok {
		return nil, fileError("OpenDir", p, "directory snapshot", ErrLimit, nil)
	}
	var scratch [16]childRef
	order, err := n.orderedChildren(ctx, scratch[:])
	if err != nil {
		return nil, backend.ContextError(ctx, "OpenDir", p, err)
	}
	for i, child := range order {
		if err := ctx.Err(); err != nil {
			return nil, backend.ContextError(ctx, "OpenDir", p, err)
		}
		entries[i] = gofs.Entry{Name: child.name, Info: child.node.info}
	}
	return backend.NewSnapshotDir(p, entries), nil
}

// Sort compact references instead of moving full metadata records. Large
// directories share the order across views, but never the writable entries
// returned by ReadDir. Racing first scans may each build a complete order.
func (n *node) orderedChildren(ctx context.Context, scratch []childRef) ([]childRef, error) {
	if cached := n.order.Load(); cached != nil {
		return *cached, nil
	}
	var publish *[]childRef
	if len(n.children) > len(scratch) {
		// OpenDir already allocated the larger entry slice.
		large := make([]childRef, len(n.children))
		scratch, publish = large, &large
	}
	order := scratch[:len(n.children)]
	i := 0
	for name, child := range n.children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key, _ := gofs.ParseName(name) // Already validated at admission.
		order[i] = childRef{key, child}
		i++
	}
	slices.SortFunc(order, func(a, b childRef) int {
		return strings.Compare(a.name.String(), b.name.String())
	})
	if publish != nil {
		n.order.CompareAndSwap(nil, publish)
	}
	return order, nil
}

func (v *view) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	n, err := v.lookup(ctx, "Open", p, false, opts.Write || opts.Create)
	if err != nil {
		return nil, err
	}
	switch n.info.Kind {
	case gofs.KindDirectory:
		return nil, gofs.ErrIsDir
	case gofs.KindSymlink:
		return nil, gofs.ErrSymlink
	case gofs.KindFile:
		return n.file.open(ctx, p, v.pool)
	default:
		return nil, gofs.ErrNotSupported
	}
}

func (v *view) deny(ctx context.Context, p gofs.Path) error {
	_, err := v.acquire(ctx, p, true)
	return err
}

func (v *view) denyCreate(ctx context.Context, p gofs.Path, s gofs.CreateSecurity) error {
	if err := s.Validate(); err != nil {
		return err
	}
	return v.deny(ctx, p)
}

func (v *view) Mkdir(ctx context.Context, p gofs.Path, s gofs.CreateSecurity) error {
	return v.denyCreate(ctx, p, s)
}

func (v *view) Remove(ctx context.Context, p gofs.Path) error { return v.deny(ctx, p) }

func (v *view) Rename(ctx context.Context, p, q gofs.Path, _ gofs.RenameOptions) error {
	if !q.IsValid() {
		return gofs.ErrInvalidPath
	}
	return v.deny(ctx, p)
}

func (v *view) CreateSymlink(ctx context.Context, p gofs.Path, _ gofs.LinkTarget, o gofs.SymlinkOptions) error {
	return v.denyCreate(ctx, p, o.Security)
}

func (v *view) Chmod(ctx context.Context, p gofs.Path, _ gofs.Mode) error { return v.deny(ctx, p) }

func (v *view) Chown(ctx context.Context, p gofs.Path, owner, group gofs.OptionalPrincipal) error {
	if !backend.ValidOwnership(owner, group) {
		return gofs.ErrInvalidOptions
	}
	return v.deny(ctx, p)
}

func (v *view) SetModTime(ctx context.Context, p gofs.Path, _ time.Time) error { return v.deny(ctx, p) }

func (v *view) CheckDirSync(ctx context.Context) error { return v.deny(ctx, gofs.Root()) }

func (v *view) SyncDir(ctx context.Context) error { return v.deny(ctx, gofs.Root()) }

func (v *view) WriteAtomic(ctx context.Context, p gofs.Path, src io.Reader, s gofs.CreateSecurity) error {
	if nilReader(src) {
		return gofs.ErrInvalidOptions
	}
	return v.denyCreate(ctx, p, s)
}

func (v *view) RenameAtomic(ctx context.Context, p, q gofs.Path, o gofs.RenameOptions) error {
	return v.Rename(ctx, p, q, o)
}
