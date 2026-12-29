package mem

import (
	"context"
	"io/fs"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(security)
// @ ensures err == nil ==> !security.Owner.Set && !security.Group.Set
func (v *memoryFS) Mkdir(ctx context.Context, p gofs.Path, security gofs.CreateSecurity /*@ , ghost q perm @*/) (err error) {
	return v.createEntry(ctx, "Mkdir", p, security, gofs.KindDirectory, gofs.LinkTarget{} /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(opts.Security)
// @ ensures err == nil ==> !opts.Security.Owner.Set && !opts.Security.Group.Set
func (v *memoryFS) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, opts gofs.SymlinkOptions /*@ , ghost q perm @*/) (err error) {
	return v.createEntry(ctx, "CreateSymlink", p, opts.Security, gofs.KindSymlink, target /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ requires kind == KindDirectory || kind == KindSymlink
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/" && validSecurity(s)
// @ ensures err == nil ==> !s.Owner.Set && !s.Group.Set
func (v *memoryFS) createEntry(ctx context.Context, op string, p gofs.Path, s gofs.CreateSecurity, kind gofs.Kind, target gofs.LinkTarget /*@ , ghost q perm @*/) (err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if err := s.Validate(); err != nil {
		return err
	}
	done, err /*@ , nodes, r @*/ := v.lockPath(ctx, op, p, true /*@ , q @*/)
	if err != nil {
		return err
	}
	// @ ghost var updated set[*memoryNode]
	err /*@ , updated @*/ = v.insertEntry(p, s, kind, target, done /*@ , nodes, r @*/)
	v.unlockTree(true /*@ , q, updated, r @*/)
	if err == context.Canceled {
		return backend.ContextError(ctx, op, p, ctx.Err())
	}
	return err
}

// @ requires memorySentinels() && v.locked(true, nodes, r) && (unfolding v.locked(true, nodes, r) in v.root != nil)
// @ requires kind == KindDirectory || kind == KindSymlink
// @ ensures v.locked(true, updated, r)
// @ ensures err == nil ==> p.value != "/" && !s.Owner.Set && !s.Group.Set
// @ ensures err != nil ==> updated == nodes
func (v *memoryFS) insertEntry(p gofs.Path, s gofs.CreateSecurity, kind gofs.Kind, target gofs.LinkTarget, done memorySignal /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (err error /*@ , ghost updated set[*memoryNode] @*/) {
	// @ unfold v.locked(true, nodes, r)
	n, parent, name, err := v.lookup(p /*@ , nodes, r @*/)
	// @ fold v.locked(true, nodes, r)
	if err != nil {
		return err /*@ , nodes @*/
	}
	if n != nil {
		return gofs.ErrExist /*@ , nodes @*/
	}
	if !v.canChange(parent /*@ , true, nodes, r @*/) {
		return gofs.ErrPermission /*@ , nodes @*/
	}
	if s.Owner.Set || s.Group.Set {
		return gofs.ErrNotSupported /*@ , nodes @*/
	}
	name, err = name.Clone()
	if err != nil {
		return err /*@ , nodes @*/
	}
	bits, perm := gofs.Mode(fs.ModeDir), gofs.Mode(0700)
	if kind == gofs.KindSymlink {
		bits = fs.ModeSymlink
		if s.Access == gofs.BackendDefault {
			perm = 0777
		}
	}
	if s.Perm.Set {
		perm = s.Perm.Value
	}
	n = &memoryNode{kind: kind, mode: bits | perm, target: target}
	if fssupport.DoneReady(done) {
		return context.Canceled /*@ , nodes @*/
	}
	// @ unfold v.locked(true, nodes, r)
	// @ registerScan(n)
	// @ fold scan(n)
	// @ fold scanAccess(n, true)
	// @ fold record(n)
	// @ addRecord(nodes, n)
	// @ updated = nodes union set[*memoryNode]{n}
	// @ fold v.locked(true, updated, r)
	v.put(parent, name, n /*@ , updated @*/)
	return nil /*@ , updated @*/
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0 && p.value != "/"
func (v *memoryFS) Remove(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (err error) {
	// @ ghost var nodes set[*memoryNode]
	// @ ghost var r perm
	_, err /*@ , nodes, r @*/ = v.lockPath(ctx, "Remove", p, true /*@ , q @*/)
	if err != nil {
		return err
	}
	defer v.unlockTree(true /*@ , q, nodes, r @*/)
	if p.IsRoot() {
		return gofs.ErrPermission
	}
	n, parent, name, err := v.slot(p /*@ , nodes, r @*/)
	if err != nil {
		return err
	}
	if n == nil {
		return gofs.ErrNotExist
	}
	if !v.canChange(parent /*@ , true, nodes, r @*/) {
		return gofs.ErrPermission
	}
	_, nonempty := v.dirStatus(n /*@ , nodes, r @*/)
	if nonempty {
		return gofs.ErrNotEmpty
	}
	v.detach(parent, name /*@ , nodes, r @*/)
	return nil
}

// @ requires memorySentinels() && v.locked(true, nodes, r) && (unfolding v.locked(true, nodes, r) in v.root != nil)
// @ ensures v.locked(true, nodes, r) && (unfolding v.locked(true, nodes, r) in v.root != nil)
// @ ensures err == nil ==> parent elem nodes && (n != nil ==> n elem nodes)
func (v *memoryFS) slot(p gofs.Path /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (n, parent *memoryNode, name gofs.Name, err error) {
	// @ unfold v.locked(true, nodes, r)
	n, parent, name, err = v.lookup(p /*@ , nodes, r @*/)
	// @ fold v.locked(true, nodes, r)
	if err == nil && parent == nil {
		return nil, nil, gofs.Name{}, gofs.ErrPermission
	}
	return n, parent, name, err
}

// @ requires n elem nodes
// @ preserves v.locked(true, nodes, r)
func (v *memoryFS) dirStatus(n *memoryNode /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) (dir, nonempty bool) {
	// @ unfold v.locked(true, nodes, r)
	// @ unfold forest(nodes)
	// @ unfold record(n)
	dir = n.kind == gofs.KindDirectory
	nonempty = n.dir != nil && len(n.dir.children) != 0
	// @ fold record(n)
	// @ fold forest(nodes)
	// @ fold v.locked(true, nodes, r)
	return dir, nonempty
}

// @ requires parent elem nodes
// @ preserves v.locked(true, nodes, r)
func (v *memoryFS) detach(parent *memoryNode, name gofs.Name /*@ , ghost nodes set[*memoryNode], ghost r perm @*/) {
	// @ unfold v.locked(true, nodes, r)
	// @ unfold forest(nodes)
	// @ unfold record(parent)
	// @ unfold scanAccess(parent, true)
	// @ unfold scan(parent)
	if parent.dir != nil {
		deleteMemoryName(parent.dir.children, name /*@ , nodes @*/)
		parent.dir.order = nil
	}
	// @ assert parent.dir == nil || (!(name elem domain(parent.dir.children)) && parent.dir.order == nil)
	// @ fold scan(parent)
	// @ fold scanAccess(parent, true)
	// @ fold record(parent)
	// @ fold forest(nodes)
	// @ fold v.locked(true, nodes, r)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(oldPath.value) > 0 && oldPath.value != "/" && newPath.value != "/" && len(newPath.value) > 0
func (v *memoryFS) Rename(ctx context.Context, oldPath, newPath gofs.Path, opts gofs.RenameOptions /*@ , ghost q perm @*/) (err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	// @ goStringLength(newPath.value)
	if !newPath.IsValid() {
		return gofs.ErrInvalidPath
	}
	// @ ghost var nodes set[*memoryNode]
	// @ ghost var r perm
	_, err /*@ , nodes, r @*/ = v.lockPath(ctx, "Rename", oldPath, true /*@ , q @*/)
	if err != nil {
		return err
	}
	defer v.unlockTree(true /*@ , q, nodes, r @*/)
	if oldPath.IsRoot() || newPath.IsRoot() {
		return gofs.ErrPermission
	}
	src, from, oldName, err := v.slot(oldPath /*@ , nodes, r @*/)
	if err != nil {
		return err
	}
	if src == nil {
		return gofs.ErrNotExist
	}
	dst, to, newName, err := v.slot(newPath /*@ , nodes, r @*/)
	if err != nil {
		return err
	}
	if !v.canChange(from /*@ , true, nodes, r @*/) || !v.canChange(to /*@ , true, nodes, r @*/) {
		return gofs.ErrPermission
	}
	if oldPath == newPath {
		return nil
	}
	if dst != nil && !opts.Replace {
		return gofs.ErrExist
	}
	// No aliases or followed links in a memory tree. A component prefix
	// therefore detects every move that would create a directory cycle.
	// @ goStringLength(oldPath.value)
	if newPath.HasPrefix(oldPath) {
		return gofs.ErrInvalidPath
	}
	if dst != nil {
		srcDir, _ := v.dirStatus(src /*@ , nodes, r @*/)
		dstDir, nonempty := v.dirStatus(dst /*@ , nodes, r @*/)
		switch {
		case srcDir && !dstDir:
			return gofs.ErrNotDir
		case !srcDir && dstDir:
			return gofs.ErrIsDir
		case nonempty:
			return gofs.ErrNotEmpty
		}
	}
	newName, err = newName.Clone()
	if err != nil {
		return err
	}
	// Insert before unlinking. All fallible work is complete and no lookup
	// can see the intermediate state.
	v.put(to, newName, src /*@ , nodes @*/)
	v.detach(from, oldName /*@ , nodes, r @*/)
	return nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> target == LinkTarget{}
func (v *memoryFS) Readlink(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (target gofs.LinkTarget, err error) {
	// @ ghost var nodes set[*memoryNode]
	// @ ghost var r perm
	_, err /*@ , nodes, r @*/ = v.lockPath(ctx, "Readlink", p, false /*@ , q @*/)
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	defer v.unlockTree(false /*@ , q, nodes, r @*/)
	// @ unfold v.locked(false, nodes, r)
	n, _, _, err := v.lookup(p /*@ , nodes, r @*/)
	if err == nil {
		if n == nil {
			err = gofs.ErrNotExist
		} else {
			// @ unfold acc(forest(nodes), r)
			// @ unfold acc(record(n), r)
			if n.kind != gofs.KindSymlink {
				err = gofs.ErrNotSymlink
			} else {
				target = n.target
			}
			// @ fold acc(record(n), r)
			// @ fold acc(forest(nodes), r)
		}
	}
	// @ fold v.locked(false, nodes, r)
	return target, err
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> mode &^ 0777 == 0
func (v *memoryFS) Chmod(ctx context.Context, p gofs.Path, mode gofs.Mode /*@ , ghost q perm @*/) (err error) {
	return v.setMetadata(ctx, "Chmod", p, gofs.WithMode(mode), memoryStamp{} /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
func (v *memoryFS) SetModTime(ctx context.Context, p gofs.Path, t time.Time /*@ , ghost q perm @*/) (err error) {
	return v.setMetadata(ctx, "SetModTime", p, gofs.OptionalMode{}, memoryStamp{modTime: t, known: true} /*@ , q @*/)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err != nil
func (v *memoryFS) Chown(ctx context.Context, p gofs.Path, owner, group gofs.OptionalPrincipal /*@ , ghost q perm @*/) (err error) {
	// @ unfold acc(v.viewState(), q)
	// @ fold acc(v.viewState(), q)
	if !backend.ValidOwnership(owner, group) {
		return gofs.ErrInvalidOptions
	}
	return v.setMetadata(ctx, "Chown", p, gofs.OptionalMode{}, memoryStamp{} /*@ , q @*/)
}

// A request with neither a mode nor a time is an ownership change.
// Memory has no principal namespace, even for the implicit owner.
// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err == nil ==> stamp.known || (mode.Set && mode.Value &^ 0777 == 0)
func (v *memoryFS) setMetadata(ctx context.Context, op string, p gofs.Path, mode gofs.OptionalMode, stamp memoryStamp /*@ , ghost q perm @*/) (err error) {
	// @ ghost var nodes set[*memoryNode]
	// @ ghost var r perm
	_, err /*@ , nodes, r @*/ = v.lockPath(ctx, op, p, true /*@ , q @*/)
	if err != nil {
		return err
	}
	defer v.unlockTree(true /*@ , q, nodes, r @*/)
	// @ unfold v.locked(true, nodes, r)
	n, _, _, err := v.lookup(p /*@ , nodes, r @*/)
	if err == nil {
		if n == nil {
			err = gofs.ErrNotExist
		} else {
			// @ unfold forest(nodes)
			// @ unfold record(n)
			switch {
			case stamp.known:
				n.stamp = stamp
			case mode.Set && mode.Value&^0777 == 0:
				n.mode = n.mode&^0777 | mode.Value
			default:
				err = gofs.ErrNotSupported
			}
			// @ fold record(n)
			// @ fold forest(nodes)
		}
	}
	// @ fold v.locked(true, nodes, r)
	return err
}
