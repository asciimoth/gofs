package gofs

import (
	"bytes"
	"fmt"
	"io"
)

// Derive expectations from the contract, independently of Validate.
func (p ConformanceProfile) openError(o OpenOptions, occupied bool) error {
	switch {
	case o.Exclusive && !o.Create, !o.Write && (o.Truncate || o.Append):
		return ErrInvalidOptions
	case !p.Writable && (o.Write || o.Create):
		return ErrPermission
	case o.Coherent && !p.Coherent, o.Append && !p.Append,
		o.Truncate && !p.Truncate, o.Exclusive && !p.Exclusive:
		return ErrNotSupported
	case occupied && o.Exclusive:
		return ErrExist
	case !occupied && !o.Create:
		return ErrNotExist
	default:
		return nil
	}
}

func (c *conformance) openFlags(p Path, opts OpenOptions) {
	occupied := p.String() == "/file"
	want := c.profile.openError(opts, occupied)
	var peer File
	var before Info
	if want != nil && occupied {
		peer, _ = c.open(c.root, p, OpenOptions{})
		c.firstByte(peer, 'a')
		before = c.stat(c.root, p, KindFile, 5)
	}
	f, err := c.root.Open(c.ctx, p, opts)
	closeFile := c.acquire(fmt.Sprintf("Open(%q, %+v)", p, opts), f, err, want)
	data := "abcde"
	if want == nil {
		if !occupied || opts.Truncate {
			data = ""
		}
		c.mode(f, opts, data)
		closeFile()
		c.denied(f.Read, ErrClosed)
		c.denied(f.Write, ErrClosed)
		c.result("second file close", f.Close(), ErrClosed)
	} else if !occupied {
		c.missing(c.root, p)
		return
	}
	// Check through a fresh reader, even for write-only or refused opens.
	after := c.stat(c.root, p, KindFile, int64(len(data)))
	if peer != nil {
		c.remaining(peer, "bcde")
		c.unchanged(before, after)
	}
	c.contents(c.root, p, data)
}

// Compare observations only when available at both calls. Unknown fields
// do not establish a change, and timestamps can use different locations.
func (c *conformance) unchanged(before, after Info) {
	c.require(before.MountProtected == after.MountProtected, "mount protection changed from %t to %t", before.MountProtected, after.MountProtected)
	if before.ModeKnown && after.ModeKnown {
		c.require(before.Mode == after.Mode, "mode changed from %v to %v", before.Mode, after.Mode)
	}
	if before.ModTimeKnown && after.ModTimeKnown {
		c.require(before.ModTime.Equal(after.ModTime), "modification time changed from %v to %v", before.ModTime, after.ModTime)
	}
	if before.Owner.Set && after.Owner.Set {
		c.require(before.Owner == after.Owner, "owner changed from %v to %v", before.Owner, after.Owner)
	}
	if before.Group.Set && after.Group.Set {
		c.require(before.Group == after.Group, "group changed from %v to %v", before.Group, after.Group)
	}
}

func (c *conformance) mode(f File, opts OpenOptions, data string) {
	if !opts.Write {
		c.denied(f.Write, ErrPermission)
	} else {
		c.write(f, nil)
		c.write(f, []byte{})
	}
	if !opts.Write || opts.Append {
		_, ok := f.(io.WriterAt)
		c.require(!ok, "file exposes WriterAt without random write access")
	}
	if opts.Write && !opts.Read {
		_, ok := f.(io.ReaderAt)
		c.require(!ok, "write-only file exposes ReaderAt")
		c.denied(f.Read, ErrPermission)
		return
	}
	for _, b := range [][]byte{nil, {}} {
		n, err := f.Read(b)
		c.require(n == 0 && (err == nil || err == io.EOF && data == ""),
			"empty read: %d, %v", n, err)
	}
	c.remaining(f, data)
}

func (c *conformance) denied(call func([]byte) (int, error), want error) {
	for _, p := range [][]byte{nil, {}, []byte("guard")} {
		before := bytes.Clone(p)
		n, err := call(p)
		c.result("refused I/O", err, want)
		c.require(n == 0 && bytes.Equal(p, before), "refused I/O: count %d, buffer %x, want 0 and %x", n, p, before)
	}
}

func (c *conformance) write(f File, p []byte) {
	before := bytes.Clone(p)
	n, err := f.Write(p)
	c.require(n == len(p) && err == nil && bytes.Equal(p, before),
		"Write(%x): count %d, error %v, input after call %x", before, n, err, p)
}

// Readers may occasionally return (0, nil). Use the same finite patience
// for one-byte probes and for reads through EOF.
func (c *conformance) read(f File, p []byte) (int, error) {
	for attempts := 1; ; attempts++ {
		n, err := f.Read(p)
		c.require(n >= 0 && n <= len(p), "Read returned %d for %d bytes", n, len(p))
		if n != 0 || err != nil {
			return n, err
		}
		c.require(attempts < 100, "Read made no progress in 100 calls")
	}
}

// Read through exact EOF. Bound both excess data and empty reads, check the
// count before slicing and consume the final prefix even when it carries EOF.
func (c *conformance) readAll(f File, limit int) []byte {
	buf := make([]byte, limit+1)
	used := 0
	for {
		n, err := c.read(f, buf[used:])
		used += n
		c.require(used <= limit, "read excess data after %d bytes", limit)
		if err != nil {
			c.result("Read", err, io.EOF)
			return buf[:used]
		}
	}
}

func (c *conformance) remaining(f File, want string) {
	got := c.readAll(f, len(want))
	c.require(string(got) == want, "read %q, want %q", got, want)
}

func (c *conformance) contents(v FS, p Path, data string) {
	f, closeFile := c.open(v, p, OpenOptions{})
	c.remaining(f, data)
	closeFile()
}

// These probes always leave more bytes to read.
func (c *conformance) firstByte(f File, want byte) {
	var b [1]byte
	n, err := c.read(f, b[:])
	c.require(n == 1 && err == nil && b[0] == want, "Read byte: %d, %q, %v, want %q", n, b, err, want)
}

func (c *conformance) independentReads() {
	p := MustPath("/file")
	for _, write := range []bool{false, true} {
		if write && !c.profile.Writable {
			continue
		}
		opts := OpenOptions{Read: true, Write: write}
		a, closeA := c.open(c.root, p, opts)
		b, closeB := c.open(c.root, p, opts)
		c.firstByte(a, 'a')
		if !write {
			c.denied(a.Write, ErrPermission)
		}
		c.firstByte(b, 'a')
		if r, ok := a.(io.ReaderAt); ok {
			var buf [1]byte
			n, err := r.ReadAt(buf[:], 3)
			c.require(n == 1 && err == nil && buf[0] == 'd', "ReadAt(3): %d, %q, %v", n, buf, err)
		}
		c.remaining(a, "bcde")
		closeA()
		c.remaining(b, "bcde")
		closeB()
		c.contents(c.root, p, "abcde")
	}
}

func (c *conformance) overwrite() {
	p := MustPath("/file")
	rw, closeFile := c.open(c.root, p, OpenOptions{Read: true, Write: true})
	c.firstByte(rw, 'a')
	c.write(rw, []byte("XY"))
	c.remaining(rw, "de")
	closeFile()
	c.contents(c.root, p, "aXYde")
}

func (c *conformance) nestedCreate() {
	p := MustPath("/dir/new")
	f, closeFile := c.open(c.root, p, OpenOptions{Write: true, Create: true})
	c.denied(f.Read, ErrPermission)
	c.write(f, []byte("a"))
	c.denied(f.Read, ErrPermission)
	c.write(f, []byte("b"))
	closeFile()
	c.stat(c.root, p, KindFile, 2)
	child, err := c.root.Sub(c.ctx, MustPath("/dir"))
	c.acquire("Sub /dir", child, err, nil)
	c.contents(child, MustPath("/new"), "ab")
	c.missing(c.root, MustPath("/new"))
}

func (c *conformance) appendStream() {
	p := MustPath("/file")
	opts := OpenOptions{Read: true, Write: true, Append: true, Coherent: c.profile.Coherent}
	rw, closeFile := c.open(c.root, p, opts)
	c.firstByte(rw, 'a')
	c.write(rw, nil)
	c.write(rw, []byte{})
	// Resizing an append handle must preserve both its read offset and
	// placement of the next write, including after a refusal.
	want := "abcde"
	c.result("resize append handle", rw.Truncate(c.ctx, 4), c.mutationError(c.profile.Resize))
	if c.profile.Resize {
		want = "abcd"
	}
	c.size(rw, int64(len(want)))
	c.firstByte(rw, 'b')
	c.write(rw, []byte("!"))
	c.remaining(rw, "")
	want += "!"
	if c.profile.Coherent {
		peer, closePeer := c.open(c.root, p, opts)
		c.write(peer, []byte("?"))
		c.remaining(rw, "?")
		closePeer()
		want += "?"
	}
	closeFile()
	c.contents(c.root, p, want)
	if !c.profile.Truncate {
		return
	}
	opts.Truncate = true
	f, closeF := c.open(c.root, p, opts)
	c.remaining(f, "")
	c.write(f, []byte("a"))
	want = "a"
	if c.profile.Coherent {
		opts.Truncate = false
		peer, closePeer := c.open(c.root, p, opts)
		c.write(peer, []byte("b"))
		c.write(f, []byte("c"))
		c.write(peer, []byte("d"))
		closePeer()
		want = "abcd"
	}
	closeF()
	c.contents(c.root, p, want)
}

// A truncation through a subview does not reset either peer's offset.
func (c *conformance) coherentCursors() {
	p := MustPath("/new")
	child, err := c.root.Sub(c.ctx, Root())
	closeChild := c.acquire("Sub /", child, err, nil)
	reader, _ := c.open(child, p, OpenOptions{Create: true, Coherent: true})
	c.denied(reader.Write, ErrPermission)
	writer, _ := c.open(c.root, p, OpenOptions{Write: true, Coherent: true})
	c.write(writer, []byte("abc"))
	c.firstByte(reader, 'a')
	c.closeRoot()
	c.open(child, p, OpenOptions{Write: true, Truncate: true, Coherent: true})
	c.remaining(reader, "")
	c.write(writer, []byte("d"))
	want := "\x00\x00d"
	if c.profile.Append {
		appender, _ := c.open(child, p, OpenOptions{Append: true, Write: true, Coherent: true})
		c.write(appender, []byte("ef"))
		want += "ef"
	}
	closeChild()
	c.remaining(reader, want)
}
