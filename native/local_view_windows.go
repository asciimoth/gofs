package native

import (
	"context"
	"strings"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// A view owns either one directory or the complete, immutable drive
// snapshot. A failed binding stays visible and never triggers a rebind.
type winView struct {
	mu     sync.Mutex
	closed bool
	active int
	root   winBinding
	drives map[byte]winBinding
}

type winBinding struct {
	h            windows.Handle
	limit, flags uint32
	protected    bool
	localNTFS    bool
	canReparse   bool
	err          error
}

// Older local NTFS volumes need the original disposition and rename
// information classes. Choose before opening a deletion handle because
// classic deletion also needs a stricter share mode.
func (b winBinding) legacyUnlinkRename() bool {
	const fileSupportsPosixUnlinkRename = 0x00000400
	return b.localNTFS && b.flags&fileSupportsPosixUnlinkRename == 0
}

func winVirtualRoot() (gofs.FS, error) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, winFailure("OpenLocal", gofs.Path{}, err, false)
	}
	return winDriveTable(mask, winBindDrive), nil
}

func winDriveTable(mask uint32, bind func(byte) winBinding) *winView {
	v := &winView{drives: make(map[byte]winBinding)}
	for letter := byte('A'); letter <= 'Z'; letter++ {
		if mask&(1<<(letter-'A')) != 0 {
			b := bind(letter)
			b.protected = true
			if b.err != nil {
				b.err = winLookupFailure("OpenLocal", gofs.Path{}, gofs.MustPath("/disk"+string(letter)), b.err)
			}
			v.drives[letter] = b
		}
	}
	return v
}

func winBindDrive(letter byte) winBinding {
	h, err := winCheckDirectory(winMetadataHandle(0, `\??\`+string(letter)+`:\`, winTraverse, winShare))
	if err != nil {
		return winBinding{err: err}
	}
	b := winBinding{h: h, protected: true}
	// Unknown volume capabilities leave ordinary lookup available. Never
	// infer persistent ACL support from a successful ordinary open.
	var fs [32]uint16
	if windows.GetVolumeInformationByHandle(h, nil, 0, nil, &b.limit, &b.flags, &fs[0], uint32(len(fs))) != nil {
		b.limit, b.flags = 0, 0
		return b
	}
	b.canReparse = b.flags&windows.FILE_SUPPORTS_REPARSE_POINTS != 0
	if windows.UTF16ToString(fs[:]) != "NTFS" {
		return b
	}
	// Wine emulates relative links but omits the reparse flag on handle
	// queries. Its EOF writes are not atomic.
	if ntdll.NewProc("wine_get_version").Find() == nil {
		b.canReparse = true
		return b
	}
	b.localNTFS = winLocalDisk(h)
	return b
}

func winExplicitRoot(letter byte, suffix string) (gofs.FS, error) {
	b := winBindDrive(letter)
	if b.err != nil {
		return nil, winFailure("OpenLocal", gofs.Path{}, b.err, false)
	}
	for suffix != "" {
		name, rest, _ := strings.Cut(suffix, `\`)
		next, err := b.anchor(name)
		err = winCloseError("OpenLocal", gofs.Path{}, winFailure("OpenLocal", gofs.Path{}, err, false), windows.CloseHandle(b.h), false)
		if err != nil {
			if next != 0 {
				err = winCloseError("OpenLocal", gofs.Path{}, err, windows.CloseHandle(next), false)
			}
			return nil, err
		}
		b.h, b.protected = next, false
		suffix = rest
	}
	return &winView{root: b}, nil
}

// A moved directory handle on Wine still serves reads but can fail
// relative renames and link publication. Keep a move guard on anchors
// outside local NTFS. The provider decides which moves it can exclude.
func (b winBinding) anchor(name string) (windows.Handle, error) {
	if err := winName(name, b.limit); err != nil {
		return 0, err
	}
	share := uint32(winGuard)
	if b.localNTFS {
		share = winShare
	}
	return winCheckDirectory(winMetadataHandle(b.h, name, winTraverse, share))
}

func (b winBinding) directory(name string, access, share uint32) (windows.Handle, error) {
	if name != "" {
		if err := winName(name, b.limit); err != nil {
			return 0, err
		}
	}
	return winCheckDirectory(winExisting(b.h, name, access, share))
}

func winCheckDirectory(h windows.Handle, err error) (windows.Handle, error) {
	if err != nil {
		return 0, err
	}
	if err = winRequire(h, gofs.KindDirectory); err != nil {
		return 0, winCloseError("OpenDir", gofs.Path{}, err, windows.CloseHandle(h), false)
	}
	return h, nil
}

func (v *winView) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return gofs.ErrClosed
	}
	v.closed = true
	return v.closeIfIdle()
}

// An active operation owns a reference even when a context callback
// retires the view. The last reference closes the anchors and reports
// any cleanup error. The caller holds mu.
func (v *winView) closeIfIdle() error {
	if !v.closed || v.active != 0 {
		return nil
	}
	if v.drives == nil {
		err := windows.CloseHandle(v.root.h)
		v.root = winBinding{}
		return winCloseError("Close", gofs.Path{}, nil, err, false)
	}
	var err error
	for _, b := range v.drives {
		if b.h != 0 {
			err = winCloseError("Close", gofs.Path{}, err, windows.CloseHandle(b.h), false)
		}
	}
	v.drives = nil
	return err
}

func (v *winView) retain() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return false
	}
	v.active++
	return true
}

func (v *winView) release() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.active--
	return v.closeIfIdle()
}

// A walk keeps its view and all native guards alive through completion.
type winWalk struct {
	view    *winView
	ctx     context.Context
	op      string
	path    gofs.Path
	guards  []windows.Handle
	applied bool
}

func (w *winWalk) hold(h windows.Handle) {
	w.guards = append(w.guards, h)
}

func (w *winWalk) check() error {
	if err := w.ctx.Err(); err != nil {
		return backend.ContextError(w.ctx, w.op, w.path, err)
	}
	return nil
}

func (v *winView) run(ctx context.Context, op string, p, to gofs.Path, change bool, work func(*winWalk) error) (err error) {
	if fssupport.NilContext(ctx) {
		return gofs.ErrInvalidOptions
	}
	if !p.IsValid() || op == "Rename" && !to.IsValid() {
		return gofs.ErrInvalidPath
	}
	if !v.retain() {
		return gofs.ErrClosed
	}
	w := &winWalk{view: v, ctx: ctx, op: op, path: p}
	defer func() { err = w.finish(winFailure(op, p, err, false), to) }()
	if (op == "Rename" && (p.IsRoot() || to.IsRoot())) || op == "Remove" && p.IsRoot() {
		return gofs.ErrPermission
	}
	if change && v.drives != nil {
		if (!p.IsRoot() && p.Parent().IsRoot()) || to.IsValid() && to.Parent().IsRoot() {
			return gofs.ErrPermission
		}
		if p.IsRoot() && (op == "Chmod" || op == "Chown" || op == "SetModTime") {
			return gofs.ErrPermission
		}
	}
	if err := w.check(); err != nil {
		return err
	}
	return work(w)
}

// Release guards in reverse order.
// A failed cleanup cannot turn a successful mutation into a safe retry.
func (w *winWalk) finish(err error, to gofs.Path) error {
	for i := len(w.guards) - 1; i >= 0; i-- {
		err = winCloseError(w.op, w.path, err, windows.CloseHandle(w.guards[i]), w.applied)
	}
	err = winCloseError(w.op, w.path, err, w.view.release(), w.applied)
	if failure, ok := err.(*gofs.OpError); ok && to.IsValid() {
		copy := *failure
		copy.NewPath = to
		return &copy
	}
	return err
}

// A slot with an empty name denotes the selected directory itself.
// Only the synthetic root lacks a native binding.
type winSlot struct {
	winBinding
	name string
}

func (w *winWalk) route(p gofs.Path) (winBinding, string, byte, error) {
	v := w.view
	raw := p.String()[1:]
	if v.drives == nil || raw == "" {
		return v.root, raw, 0, nil
	}
	first, rest, _ := strings.Cut(raw, "/")
	letter := winDriveLetter(first)
	b, ok := v.drives[letter]
	if !ok {
		prefix := gofs.MustPath(p.String()[:1+len(first)])
		return winBinding{}, "", 0, winLookupFailure(w.op, w.path, prefix, gofs.ErrNotExist)
	}
	return b, rest, letter, nil
}

func (w *winWalk) slot(p gofs.Path) (winSlot, error) {
	b, raw, _, err := w.route(p)
	if err != nil {
		return winSlot{}, err
	}
	if b.err != nil {
		// A failed binding still names a synthetic directory. Only
		// access to its contents or acquisition needs the native root.
		if raw == "" && (w.op == "Open" || w.op == "Readlink") {
			return winSlot{winBinding: b}, nil
		}
		return winSlot{}, b.err
	}
	for {
		name, rest, more := strings.Cut(raw, "/")
		if !more {
			if name != "" {
				if err = winName(name, b.limit); err != nil {
					return winSlot{}, winLookupFailure(w.op, w.path, p, err)
				}
			}
			return winSlot{b, name}, nil
		}
		if err = w.check(); err != nil {
			return winSlot{}, err
		}
		share := uint32(winGuard)
		if w.op == "Rename" && p != w.path {
			// A destination ancestor can be the already DELETE-open source.
			share = winShare
		}
		h, err := b.directory(name, winTraverse, share)
		if err != nil {
			prefix := gofs.MustPath(p.String()[:len(p.String())-len(rest)-1])
			return winSlot{}, winLookupFailure(w.op, w.path, prefix, err)
		}
		w.hold(h)
		b.h, b.protected = h, false
		raw = rest
	}
}

func (v *winView) cloneTable() (*winView, error) {
	child := &winView{drives: make(map[byte]winBinding)}
	for letter, b := range v.drives {
		if b.h != 0 {
			h, err := winDup(b.h)
			if err != nil {
				return nil, winCloseError("Sub", gofs.Root(), err, child.Close(), false)
			}
			b.h = h
		}
		child.drives[letter] = b
	}
	return child, nil
}

func (v *winView) Sub(ctx context.Context, p gofs.Path) (gofs.FS, error) {
	var child *winView
	err := v.run(ctx, "Sub", p, gofs.Path{}, false, func(w *winWalk) error {
		if v.drives != nil && p.IsRoot() {
			var err error
			child, err = v.cloneTable()
			return err
		}
		slot, err := w.slot(p)
		if err != nil {
			return err
		}
		b := slot.winBinding
		if slot.name == "" {
			b.h, err = winDup(b.h)
		} else {
			b.h, err = b.anchor(slot.name)
			b.protected = false
		}
		if err == nil {
			child = &winView{root: b}
		}
		return err
	})
	if err != nil {
		if child != nil {
			err = winCloseError("Sub", p, err, child.Close(), false)
		}
		return nil, err
	}
	return child, nil
}

// Lstat reads the root's principals from its anchor, just as it does
// for a named entry. Never require descriptor access to bind a view.
func winMetadataHandle(parent windows.Handle, name string, access, share uint32) (windows.Handle, error) {
	h, err := winExisting(parent, name, access|windows.READ_CONTROL, share)
	if winCode(err) == gofs.ErrPermission {
		return winExisting(parent, name, access, share)
	}
	return h, err
}

func (s winSlot) inspect() (gofs.Info, error) {
	if s.name == "" {
		return winInfo(s.h, s.protected)
	}
	h, err := winMetadataHandle(s.h, s.name, 0, winShare)
	if err != nil {
		return gofs.Info{}, err
	}
	info, err := winInfo(h, false)
	return info, winCloseError("Lstat", gofs.Path{}, err, windows.CloseHandle(h), false)
}

func (v *winView) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	var info gofs.Info
	err := v.run(ctx, "Lstat", p, gofs.Path{}, false, func(w *winWalk) error {
		if v.drives != nil && (p.IsRoot() || p.Parent().IsRoot()) {
			_, _, _, err := w.route(p)
			info = gofs.Info{Kind: gofs.KindDirectory, MountProtected: !p.IsRoot()}
			return err
		}
		slot, err := w.slot(p)
		if err == nil {
			info, err = slot.inspect()
		}
		return err
	})
	if err != nil {
		return gofs.Info{}, err
	}
	return info, nil
}
