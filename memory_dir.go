package gofs

import (
	"context"
	"io"
)

type memoryDir struct {
	entries []Entry
	path    Path
	split   bool // An earlier read consumed part of this snapshot.
	eof     bool
	closed  bool
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err == nil ==> d != nil && d.dirState(false)
// @ ensures err != nil ==> d == nil
func (v *memoryFS) OpenDir(ctx context.Context, path Path /*@ , ghost q perm @*/) (d Dir, err error) {
	entries, err := v.directorySnapshot(ctx, path) // @ with: q
	if err != nil {
		return nil, err
	}
	d = &memoryDir{entries: entries, path: path}
	// @ fold d.dirState(false)
	return d, nil
}

// @ requires acc(d) && d.closed == closed && entryBuffer(d.entries)
// @ requires len(d.entries) <= maxMemoryLen && (d.eof ==> len(d.entries) == 0)
// @ requires closed ==> len(d.entries) == 0 && !d.eof
// @ requires ErrClosed != nil && ErrInvalidOptions != nil && io.EOF != nil
// @ requires isComparable(ErrInvalidOptions) && isComparable(io.EOF)
// @ ensures acc(d) && entryBuffer(d.entries) && entryBuffer(entries)
// @ ensures len(d.entries) <= maxMemoryLen && (d.eof ==> len(d.entries) == 0)
// @ ensures cap(entries) == len(entries)
// @ ensures maxEntries > 0 && err == nil ==> 0 < len(entries) && len(entries) <= maxEntries
// @ ensures err != nil ==> len(entries) == 0
// @ ensures maxEntries <= 0 && err == nil ==> entries != nil && d.eof && len(d.entries) == 0
// @ ensures ctx == nil ==> err == ErrInvalidOptions && d.eof == old(d.eof)
// @ ensures len(entries) + len(d.entries) == old(len(d.entries))
// @ ensures err == nil && len(d.entries) == 0 ==> d.entries == nil
// @ ensures unfolding entryBuffer(entries) in forall i int :: 0 <= i && i < len(entries) ==> entryValue(&entries[i]) == old(unfolding entryBuffer(d.entries) in entryValue(&d.entries[i]))
// @ ensures unfolding entryBuffer(d.entries) in forall i int :: 0 <= i && i < len(d.entries) ==> entryValue(&d.entries[i]) == old(unfolding entryBuffer(d.entries) in entryValue(&d.entries[len(entries)+i]))
// @ ensures d.closed == closed && (closed ==> err != nil && len(d.entries) == 0 && !d.eof)
// @ ensures old(d.eof) ==> d.eof
// @ ensures !old(d.eof) && d.eof && maxEntries > 0 ==> err == io.EOF
// @ ensures !old(d.eof) && d.eof && maxEntries <= 0 ==> err == nil
// @ ensures old(d.eof) && !closed && maxEntries > 0 ==> err == io.EOF || err == ErrInvalidOptions
func (d *memoryDir) ReadDir(ctx context.Context, maxEntries int /*@ , ghost closed bool @*/) (entries []Entry, err error) {
	// @ fold entryBuffer(nil)

	if nilContext(ctx) {
		return nil, ErrInvalidOptions
	}
	if d.closed {
		return nil, ErrClosed
	}
	if !d.eof {
		if err := ctx.Err(); err != nil {
			return nil, contextError(ctx, "ReadDir", d.path, err)
		}
	}
	if len(d.entries) == 0 && maxEntries > 0 {
		d.eof = true
		return nil, io.EOF
	}
	n := maxEntries
	if n <= 0 || n > len(d.entries) {
		n = len(d.entries)
	}
	// Transfer the snapshot directly only when returning it in full.
	// Even the last small batch could otherwise retain the entire array.
	// @ unfold entryBuffer(d.entries)
	// @ ghost oldEntries := d.entries
	batch := d.entries[:n:n]
	d.entries = d.entries[n:]
	d.eof = maxEntries <= 0
	if len(d.entries) == 0 {
		d.entries = nil
	}
	// @ assert forall i int :: { &d.entries[i] } 0 <= i && i < len(d.entries) ==> &d.entries[i] == &oldEntries[n+i]
	// @ assert forall i int :: { &batch[i] } 0 <= i && i < len(batch) ==> &batch[i] == &oldEntries[i]
	// @ fold entryBuffer(d.entries)
	// @ fold entryBuffer(batch)
	if len(batch) == 0 {
		entries = emptyEntries()
		// @ fold entryBuffer(entries)
		return entries, nil
	}
	if d.split || len(d.entries) > 0 {
		d.split = true
		return copyMemoryBatch(batch), nil
	}
	return batch, nil
}

// @ requires entryBuffer(src) && len(src) <= maxMemoryLen
// @ ensures entryBuffer(dst) && len(dst) == len(src) && cap(dst) == len(src)
// @ ensures unfolding entryBuffer(dst) in forall i int :: 0 <= i && i < len(dst) ==> entryValue(&dst[i]) == old(unfolding entryBuffer(src) in entryValue(&src[i]))
func copyMemoryBatch(src []Entry) (dst []Entry) {
	dst = make([]Entry, len(src))
	// @ unfold entryBuffer(src)
	// @ invariant 0 <= i && i <= len(src)
	// @ invariant forall j int :: { &dst[j] } i <= j && j < len(dst) ==> acc(&dst[j])
	// @ invariant forall j int :: { &dst[j] } 0 <= j && j < i ==> ownedEntry(&dst[j])
	// @ invariant forall j int :: { &src[j] } i <= j && j < len(src) ==> ownedEntry(&src[j])
	// @ invariant forall j int :: i <= j && j < len(src) ==> entryValue(&src[j]) == old(unfolding entryBuffer(src) in entryValue(&src[j]))
	// @ invariant forall j int :: 0 <= j && j < i ==> entryValue(&dst[j]) == old(unfolding entryBuffer(src) in entryValue(&src[j]))
	for i := 0; i < len(src); i++ {
		// @ unfold ownedEntry(&src[i])
		dst[i] = src[i]
		// @ fold ownedEntry(&dst[i])
	}
	// @ fold entryBuffer(dst)
	return dst
}

// @ requires acc(d) && d.closed == closed && ErrClosed != nil
// @ requires closed ==> len(d.entries) == 0 && !d.eof
// @ ensures acc(d) && d.closed && len(d.entries) == 0 && !d.eof
// @ ensures (err != nil) == old(d.closed)
func (d *memoryDir) Close( /*@ ghost closed bool @*/ ) (err error) {
	if d.closed {
		return ErrClosed
	}
	d.entries = nil
	d.path = Path{}
	d.eof = false
	d.closed = true
	return nil
}
