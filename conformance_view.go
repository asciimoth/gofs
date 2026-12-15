package gofs

import (
	"context"
	"encoding/json"
	"io"
	"slices"
)

// Each rejection must return zero metadata or a genuine nil interface.
func (c *conformance) rejected(ctx context.Context, p Path, want error) {
	info, err := c.root.Lstat(ctx, p)
	c.result("Lstat "+p.String(), err, want)
	c.require(info == (Info{}), "failed Lstat(%q) returned %+v", p, info)
	f, err := c.root.Open(ctx, p, OpenOptions{})
	c.acquire("Open "+p.String(), f, err, want)
	c.rejectDirectory(ctx, p, want)
}

func (c *conformance) rejectDirectory(ctx context.Context, p Path, want error) {
	d, err := c.root.OpenDir(ctx, p)
	c.acquire("OpenDir "+p.String(), d, err, want)
	v, err := c.root.Sub(ctx, p)
	c.acquire("Sub "+p.String(), v, err, want)
}

type nilTestContext struct{ context.Context }

func (c *conformance) invalid() {
	c.rejected(c.ctx, Path{}, ErrInvalidPath)
	for _, ctx := range []context.Context{nil, (*nilTestContext)(nil)} {
		c.rejected(ctx, Root(), ErrInvalidOptions)
	}
	for _, opts := range []OpenOptions{
		{Append: true}, {Truncate: true}, {Exclusive: true},
		{Security: CreateSecurity{Access: OwnerOnly}},
		{Security: CreateSecurity{Perm: WithMode(0)}},
		{Security: CreateSecurity{Owner: foreignOwner()}},
		{Security: CreateSecurity{Group: foreignOwner()}},
		{Write: true, Create: true, Truncate: true, Security: CreateSecurity{Perm: WithMode(01000)}},
		{Create: true, Security: CreateSecurity{Owner: WithPrincipal(PrincipalID{})}},
	} {
		f, err := c.root.Open(c.ctx, MustPath("/file"), opts)
		c.acquire("Open with invalid options", f, err, ErrInvalidOptions)
	}
}

func (c *conformance) validation() {
	c.invalid()
	c.rejected(c.canceled(), Root(), context.Canceled)
	if c.profile.Writable {
		p := MustPath("/missing")
		f, err := c.root.Open(c.canceled(), p, OpenOptions{Create: true, Exclusive: c.profile.Exclusive})
		c.acquire("canceled create", f, err, context.Canceled)
		c.missing(c.root, p)
	}
	c.stat(c.root, Root(), KindDirectory, 0)
	c.contents(c.root, MustPath("/file"), "abcde")
	c.closeRoot()
	c.invalid()
	c.rejected(c.ctx, Root(), ErrClosed)
	c.result("second view close", c.root.Close(), ErrClosed)
	f, err := c.root.Open(c.ctx, MustPath("/missing"), OpenOptions{Create: true})
	c.acquire("create after close", f, err, ErrClosed)
}

func (c *conformance) lookup() {
	c.stat(c.root, MustPath("/file"), KindFile, 5)
	c.stat(c.root, MustPath("/dir/inner"), KindFile, 6)
	c.rejectDirectory(c.ctx, MustPath("/file"), ErrNotDir)
	c.rejected(c.ctx, MustPath("/missing"), ErrNotExist)
	c.rejected(c.ctx, MustPath("/missing/child"), ErrNotExist)
	c.rejected(c.ctx, MustPath("/file/child"), ErrNotDir)
	c.checkSlot("/", KindDirectory, ErrIsDir)
	// The root is already known to be a directory, even on a backend
	// that cannot grant coherent streams or reserve a vacant name.
	f, err := c.root.Open(c.ctx, Root(), OpenOptions{Coherent: true})
	c.acquire("coherent open at root", f, err, ErrIsDir)
	f, err = c.root.Open(c.ctx, Root(), OpenOptions{Create: true, Exclusive: true, Coherent: true})
	want := ErrExist
	if !c.profile.Writable {
		want = ErrPermission
	}
	c.acquire("exclusive coherent create at root", f, err, want)
	c.checkSlot("/dir", KindDirectory, ErrIsDir)
	c.createRefusal("/missing/child", ErrNotExist, ErrNotExist)
	c.createRefusal("/file/child", ErrNotDir, ErrNotDir)
	if c.profile.Symlinks {
		for _, name := range []string{"/link", "/dangling"} {
			c.checkSlot(name, KindSymlink, ErrSymlink)
			c.rejectDirectory(c.ctx, MustPath(name), ErrSymlink)
			c.rejected(c.ctx, MustPath(name+"/inner"), ErrSymlink)
			c.createRefusal(name+"/new", ErrSymlink, ErrSymlink)
		}
		c.missing(c.root, MustPath("/dir/new"))
	}
	c.missing(c.root, MustPath("/missing"))
	c.contents(c.root, MustPath("/file"), "abcde")
}

func (c *conformance) checkSlot(name string, kind Kind, want error) {
	p := MustPath(name)
	c.stat(c.root, p, kind, 0)
	f, err := c.root.Open(c.ctx, p, OpenOptions{})
	c.acquire("Open "+name, f, err, want)
	c.createRefusal(name, want, ErrExist)
	c.stat(c.root, p, kind, 0)
}

func (c *conformance) createRefusal(name string, ordinary, exclusive error) {
	if !c.profile.Writable {
		ordinary, exclusive = ErrPermission, ErrPermission
	}
	p := MustPath(name)
	f, err := c.root.Open(c.ctx, p, OpenOptions{Create: true})
	c.acquire("create "+name, f, err, ordinary)
	if !c.profile.Writable || c.profile.Exclusive {
		f, err := c.root.Open(c.ctx, p, OpenOptions{Create: true, Exclusive: true})
		c.acquire("exclusive create "+name, f, err, exclusive)
	}
}

// Cancel the acquisition context and close both ancestors before using
// their descendants. The two roots have distinct names in scope.
func (c *conformance) lifetime() {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	peer, err := c.root.Sub(ctx, Root())
	closePeer := c.acquire("Sub /", peer, err, nil)
	child, err := c.root.Sub(ctx, MustPath("/dir"))
	closeChild := c.acquire("Sub /dir", child, err, nil)
	f, err := child.Open(ctx, MustPath("/inner"), OpenOptions{})
	c.acquire("Open /inner", f, err, nil)
	d, err := child.OpenDir(ctx, Root())
	c.acquire("OpenDir in subview", d, err, nil)
	cancel()
	c.closeRoot()
	c.contents(peer, MustPath("/file"), "abcde")
	closePeer()
	c.stat(child, Root(), KindDirectory, 0)
	c.missing(child, MustPath("/file"))
	inner := MustPath("/inner")
	if !c.profile.Writable {
		w, err := child.Open(c.ctx, inner, OpenOptions{Write: true})
		c.acquire("write in read-only subview", w, err, ErrPermission)
		before := c.stat(child, inner, KindFile, 6)
		c.rejectChanges(child, c.ctx, inner, ErrPermission)
		c.unchanged(before, c.stat(child, inner, KindFile, 6))
		c.missing(child, MustPath("/missing"))
	}
	c.contents(child, inner, "inside")
	closeChild()
	c.size(f, 6)
	c.remaining(f, "inside")
	batch, err := d.ReadDir(c.ctx, 0)
	c.result("subview ReadDir", err, nil)
	c.require(len(batch) == 1 && batch[0].Name.String() == "inner", "subview listing: %+v", batch)
	c.metadata("inner", batch[0].Info, KindFile, 6)
}

func (c *conformance) directory() {
	d, err := c.root.OpenDir(c.ctx, MustPath("/empty"))
	closeEmpty := c.acquire("OpenDir /empty", d, err, nil)
	c.exhausted(d)
	closeEmpty()

	// Open all cursors first so sharing either position or lifetime fails.
	limits := [...]int{1, 0, -1, 2}
	var scans [len(limits)]Dir
	var releases [len(limits)]func()
	for i := range limits {
		scans[i], err = c.root.OpenDir(c.ctx, Root())
		releases[i] = c.acquire("OpenDir /", scans[i], err, nil)
	}
	c.closeRoot()
	for i, limit := range limits {
		d := scans[i]
		c.dirError(d, nil, 1, ErrInvalidOptions)
		c.dirError(d, (*nilTestContext)(nil), 0, ErrInvalidOptions)
		c.dirError(d, c.canceled(), 1, context.Canceled)
		first, err := d.ReadDir(c.ctx, 1)
		c.result("first ReadDir", err, nil)
		c.require(len(first) == 1, "ReadDir(1) returned %d entries", len(first))
		saved := first[0]
		if i != 0 { // First cursor closes early.
			c.dirError(d, c.canceled(), 0, context.Canceled)
			rest := c.drain(d, limit, 4)
			// A successful drain must record EOF before another read can mask it.
			c.dirError(d, c.canceled(), 1, io.EOF)
			c.exhausted(d)
			c.listing(append(rest, saved))
		}
		releases[i]()
		c.require(first[0] == saved, "first batch changed across read or close")
		c.dirError(d, nil, 0, ErrInvalidOptions)
		c.dirError(d, c.ctx, 1, ErrClosed)
		c.dirError(d, c.ctx, 0, ErrClosed)
		c.result("second directory close", d.Close(), ErrClosed)
	}
}

func (c *conformance) dirError(d Dir, ctx context.Context, limit int, want error) {
	entries, err := d.ReadDir(ctx, limit)
	c.result("ReadDir", err, want)
	c.require(len(entries) == 0, "ReadDir(%d) returned entries with %v: %+v", limit, err, entries)
}

func (c *conformance) exhausted(d Dir) {
	for _, n := range []int{0, -1, 0} {
		batch, err := d.ReadDir(c.ctx, n)
		c.result("drain exhausted cursor", err, nil)
		c.require(batch != nil && len(batch) == 0, "ReadDir(%d) at end: %#v", n, batch)
		data, err := json.Marshal(batch)
		c.require(err == nil && string(data) == "[]", "empty listing encoded as %q, %v", data, err)
		c.dirError(d, c.ctx, 1, io.EOF)
		c.dirError(d, c.canceled(), 1, io.EOF)
	}
}

// Bound the scan even if a broken cursor returns the same page forever.
func (c *conformance) drain(d Dir, limit, maxEntries int) []Entry {
	var entries []Entry
	for {
		batch, err := d.ReadDir(c.ctx, limit)
		if limit > 0 && err == io.EOF {
			c.require(len(batch) == 0, "positive ReadDir returned entries with EOF")
			return entries
		}
		c.result("ReadDir", err, nil)
		if limit <= 0 {
			c.require(batch != nil, "ReadDir(%d) returned a nil slice", limit)
		} else {
			c.require(len(batch) > 0 && len(batch) <= limit, "ReadDir(%d) returned %d entries", limit, len(batch))
		}
		c.require(len(batch) <= maxEntries-len(entries),
			"ReadDir(%d) returned %d entries after %d", limit, len(batch), len(entries))
		// Callers explicitly close the cursor after draining it. Compare
		// every original batch with its copy after those reads and close.
		start := len(entries)
		entries = append(entries, batch...)
		saved := entries[start:]
		c.t.Cleanup(func() {
			if !slices.Equal(batch, saved) {
				c.t.Errorf("ReadDir(%d) batch changed across read or close at offset %d", limit, start)
			}
		})
		if limit <= 0 {
			return entries
		}
	}
}

func (c *conformance) listing(entries []Entry) {
	want := map[string]Kind{"file": KindFile, "dir": KindDirectory, "empty": KindDirectory}
	if c.profile.Symlinks {
		want["link"], want["dangling"] = KindSymlink, KindSymlink
	}
	for _, e := range entries {
		name := e.Name.String()
		kind, ok := want[name]
		c.require(ok, "unexpected or repeated child %q", name)
		c.metadata(name, e.Info, kind, 5)
		delete(want, name)
	}
	c.require(len(want) == 0, "missing children: %v", want)
}
