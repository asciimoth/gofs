package gofs

import (
	"context"
	"io"
)

type memoryDir struct {
	entries  []Entry
	path     Path
	terminal error
	closed   bool
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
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
// @ requires len(d.entries) <= maxMemoryLen
// @ requires closed ==> len(d.entries) == 0 && d.terminal == nil
// @ requires ErrClosed != nil && ErrInvalidOptions != nil && io.EOF != nil
// @ requires isComparable(ErrInvalidOptions) && isComparable(io.EOF) && isComparable(d.terminal)
// @ ensures acc(d) && entryBuffer(d.entries) && entryBuffer(entries)
// @ ensures len(d.entries) <= maxMemoryLen
// @ ensures cap(entries) == len(entries)
// @ ensures err == nil ==> 0 < len(entries) && len(entries) <= maxEntries
// @ ensures err != nil ==> len(entries) == 0
// @ ensures isComparable(d.terminal)
// @ ensures maxEntries <= 0 || ctx == nil ==> err == ErrInvalidOptions && d.terminal == old(d.terminal)
// @ ensures d.terminal == old(d.terminal) ==> len(entries) + len(d.entries) == old(len(d.entries))
// @ ensures d.terminal != old(d.terminal) ==> len(entries) == 0 && d.entries == nil
// @ ensures err == nil && len(d.entries) == 0 ==> d.entries == nil
// @ ensures unfolding entryBuffer(entries) in forall i int :: 0 <= i && i < len(entries) ==> entryValue(&entries[i]) == old(unfolding entryBuffer(d.entries) in entryValue(&d.entries[i]))
// @ ensures unfolding entryBuffer(d.entries) in forall i int :: 0 <= i && i < len(d.entries) ==> entryValue(&d.entries[i]) == old(unfolding entryBuffer(d.entries) in entryValue(&d.entries[len(entries)+i]))
// @ ensures d.closed == closed && (closed ==> err != nil && len(d.entries) == 0 && d.terminal == nil)
// @ ensures old(d.terminal) != nil ==> d.terminal == old(d.terminal)
// @ ensures old(d.terminal) == nil && d.terminal != nil ==> err == d.terminal
// @ ensures old(d.terminal) != nil && !closed && maxEntries > 0 ==> err == d.terminal || err == ErrInvalidOptions
func (d *memoryDir) ReadDir(ctx context.Context, maxEntries int /*@ , ghost closed bool @*/) (entries []Entry, err error) {
	// @ fold entryBuffer(nil)

	if nilContext(ctx) || maxEntries <= 0 {
		return nil, ErrInvalidOptions
	}
	if d.closed {
		return nil, ErrClosed
	}
	if d.terminal != nil {
		return nil, d.terminal
	}
	if err := ctx.Err(); err != nil {
		d.terminal = contextError(ctx, "ReadDir", d.path, err)
	} else if len(d.entries) == 0 {
		d.terminal = io.EOF
	}
	if d.terminal != nil {
		d.entries = nil
		// @ fold entryBuffer(d.entries)
		return nil, d.terminal
	}
	n := maxEntries
	if n > len(d.entries) {
		n = len(d.entries)
	}
	// Cap the returned slice so appending cannot overwrite the next batch.
	// @ unfold entryBuffer(d.entries)
	// @ ghost oldEntries := d.entries
	batch := d.entries[:n:n]
	d.entries = d.entries[n:]
	if len(d.entries) == 0 {
		d.entries = nil
	}
	// @ assert forall i int :: { &d.entries[i] } 0 <= i && i < len(d.entries) ==> &d.entries[i] == &oldEntries[n+i]
	// @ assert forall i int :: { &batch[i] } 0 <= i && i < len(batch) ==> &batch[i] == &oldEntries[i]
	// @ fold entryBuffer(d.entries)
	// @ fold entryBuffer(batch)
	return batch, nil
}

// @ requires acc(d) && d.closed == closed && ErrClosed != nil
// @ requires closed ==> len(d.entries) == 0 && d.terminal == nil
// @ ensures acc(d) && d.closed && len(d.entries) == 0 && d.terminal == nil
// @ ensures (err != nil) == old(d.closed)
func (d *memoryDir) Close( /*@ ghost closed bool @*/ ) (err error) {
	if d.closed {
		return ErrClosed
	}
	d.entries = nil
	d.path = Path{}
	d.terminal = nil
	d.closed = true
	return nil
}
