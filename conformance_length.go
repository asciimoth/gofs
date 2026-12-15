package gofs

import "context"

func (c *conformance) size(f File, want int64) {
	if !c.profile.Size {
		c.sizeError(f, c.ctx, ErrNotSupported)
		return
	}
	got, err := f.Size(c.ctx)
	c.result("Size", err, nil)
	c.require(got == want, "Size = %d, want %d", got, want)
}

func (c *conformance) sizeError(f File, ctx context.Context, want error) {
	got, err := f.Size(ctx)
	c.result("Size", err, want)
	c.require(got == 0, "failed Size returned %d with %v", got, err)
}

func (c *conformance) length() {
	v, ctx, p := c.root, c.ctx, MustPath("/file")
	ro, closeFile := c.open(v, p, OpenOptions{})
	c.firstByte(ro, 'a')
	c.size(ro, 5)
	if c.profile.Size {
		c.sizeError(ro, c.canceled(), context.Canceled)
	}
	c.result("read-only resize", ro.Truncate(ctx, 2), ErrPermission)
	c.remaining(ro, "bcde")
	for _, closed := range []bool{false, true} {
		if closed {
			closeFile()
			c.sizeError(ro, ctx, ErrClosed)
			c.result("closed Truncate", ro.Truncate(ctx, 0), ErrClosed)
		}
		c.result("negative size", ro.Truncate(ctx, -1), ErrInvalidOptions)
		for _, invalid := range []context.Context{nil, (*nilTestContext)(nil)} {
			c.sizeError(ro, invalid, ErrInvalidOptions)
			c.result("invalid Truncate", ro.Truncate(invalid, 0), ErrInvalidOptions)
		}
	}
	c.contents(v, p, "abcde")
	if !c.profile.Writable {
		return
	}
	wo, closeWriter := c.open(v, p, OpenOptions{Write: true})
	c.size(wo, 5)
	closeWriter()
	f, release := c.open(v, p, OpenOptions{Read: true, Write: true})
	c.firstByte(f, 'a')
	c.result("negative Truncate", f.Truncate(ctx, -1), ErrInvalidOptions)
	c.size(f, 5)
	if c.profile.Resize {
		c.result("canceled resize", f.Truncate(c.canceled(), 0), context.Canceled)
	} else {
		c.result("unsupported Truncate", f.Truncate(ctx, 0), ErrNotSupported)
	}
	// Observe the entire suffix before a successful resize can mask a
	// change made by a refused call. Check the visible bytes on reopen.
	c.remaining(f, "bcde")
	release()
	c.contents(v, p, "abcde")
	if !c.profile.Size && !c.profile.Resize {
		return
	}
	data := "abcde"
	if c.profile.Resize {
		data = c.resizeStream(p)
	}
	if c.profile.Rename {
		c.heldLength(p, MustPath("/dir/moved"), data)
	} else if !c.profile.Remove || c.profile.NoOpenRemove {
		c.heldLength(p, p, data)
	}
	if c.profile.Remove && !c.profile.NoOpenRemove {
		c.heldLength(MustPath("/dir/inner"), Path{}, "inside")
	}
}

func (c *conformance) resizeStream(p Path) string {
	f, release := c.open(c.root, p, OpenOptions{Read: true, Write: true})
	c.firstByte(f, 'a')
	c.firstByte(f, 'b')
	c.result("shrink", f.Truncate(c.ctx, 1), nil)
	c.size(f, 1)
	c.write(f, []byte("x"))
	c.size(f, 3)
	c.result("grow", f.Truncate(c.ctx, 5), nil)
	c.remaining(f, "\x00\x00")
	c.size(f, 5)
	release()
	const want = "a\x00x\x00\x00"
	c.contents(c.root, p, want)
	return want
}

// current is the object's path after the namespace change, or zero for
// unlink. Reuse the old name before querying or resizing the held object.
func (c *conformance) heldLength(p, current Path, data string) {
	v, ctx := c.root, c.ctx
	var peer File
	if c.profile.Coherent {
		peer, _ = c.open(v, p, OpenOptions{Coherent: true})
	}
	writer, finish := c.open(v, p, OpenOptions{Write: true, Append: c.profile.Append, Coherent: c.profile.Coherent})
	checkSize := func() {
		c.size(writer, int64(len(data)))
		if peer != nil {
			c.size(peer, int64(len(data)))
		}
	}
	if current != p {
		if current.IsValid() {
			c.result("move open file", v.Rename(ctx, p, current, RenameOptions{}), nil)
		} else {
			c.result("unlink open file", v.Remove(ctx, p), nil)
		}
		c.missing(v, p)
		replacement, closeNew := c.open(v, p, OpenOptions{Write: true, Create: true})
		c.write(replacement, []byte("replacement"))
		closeNew()
	}
	checkSize()
	if c.profile.Resize {
		c.result("resize opened object", writer.Truncate(ctx, 2), nil)
		data = data[:2]
		checkSize()
	}
	c.write(writer, []byte("!"))
	if c.profile.Append {
		data += "!"
	} else {
		data = "!" + data[1:]
	}
	checkSize()
	if peer != nil {
		c.remaining(peer, data)
	}
	finish()
	if current != p {
		c.contents(v, p, "replacement")
	}
	if current.IsValid() {
		c.contents(v, current, data)
	}
}
