package native

import (
	"context"
	"io"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Each native cursor owns a fresh file object. A duplicate would share
// enumeration state with the original, even with a separate Go buffer.
type winDir struct {
	winBinding
	path         gofs.Path
	buf, pending []byte
	terminal     error
}

// @ requires d.dirState(closed)
// @ ensures d.dirState(true)
func (d *winDir) Close( /*@ ghost closed bool @*/ ) (err error) {
	// @ unfold d.dirState(closed)
	if d.h == 0 {
		// @ fold d.dirState(true)
		return gofs.ErrClosed
	}
	err = winCloseError("Close", d.path, nil, windows.CloseHandle(d.h), false)
	*d = winDir{}
	// @ fold winRecords(d.buf, d.pending)
	// @ fold d.dirState(true)
	return err
}

// Query only names. A single literal inspection supplies the entire
// metadata record, including the tag and the current size of an open file.
//
// @ requires acc(d) && d.h != 0 && winRecords(d.buf, d.pending) && winDirSentinels()
// @ ensures acc(d) && d.h == old(d.h) && d.path == old(d.path) && winRecords(d.buf, d.pending)
func (d *winDir) next() (gofs.Entry, error) {
	// @ unfold winRecords(d.buf, d.pending)
	if len(d.pending) == 0 {
		if len(d.buf) == 0 {
			d.buf = winAlignedBuffer(winDirBufferSize)
		}
		buf, err := winQueryDir(d.h, d.buf)
		if err != nil {
			// @ fold winRecords(d.buf, d.pending)
			return gofs.Entry{}, err
		}
		d.pending = buf
		// @ fold winRecords(d.buf, d.pending)
		return gofs.Entry{}, nil // recheck cancellation before consuming the record
	}
	// @ ghost previous := d.pending
	// @ assert acc(d.pending, 1/2)
	name, rest, err := winDirRecord(d.pending)
	if err != nil {
		// @ fold winRecords(d.buf, d.pending)
		return gofs.Entry{}, err
	}
	d.pending = rest
	// @ assert forall j int :: { &rest[j] } 0 <= j && j < len(rest) ==> &rest[j] == &previous[len(previous)-len(rest)+j]
	// @ fold winRecords(d.buf, d.pending)
	if name == "." || name == ".." {
		return gofs.Entry{}, nil
	}
	// @ goStringLength(name)
	parsed, err := gofs.ParseName(name)
	if err != nil {
		return gofs.Entry{}, winLookupFailure("ReadDir", d.path, gofs.Path{}, err)
	}
	var info gofs.Info
	if err = winName(name, d.limit); err == nil {
		info, err = (winSlot{d.winBinding, name}).inspect()
		if winMissingLeaf(err) {
			return gofs.Entry{}, nil
		}
	}
	if err != nil {
		// @ goStringLength(d.path.value)
		component, _ := d.path.Child(parsed)
		return gofs.Entry{}, winLookupFailure("ReadDir", d.path, component, err)
	}
	return gofs.Entry{Name: parsed, Info: info}, nil
}

// @ requires d.dirState(closed)
// @ ensures d.dirState(closed) && entryBuffer(out)
// @ ensures maxEntries <= 0 && err == nil ==> out != nil
// @ ensures maxEntries > 0 && err == nil ==> 0 < len(out) && len(out) <= maxEntries
// @ ensures maxEntries > 0 && err != nil ==> len(out) == 0
// @ ensures closed ==> err != nil && len(out) == 0
func (d *winDir) ReadDir(ctx context.Context, maxEntries int /*@ , ghost closed bool @*/) (out []gofs.Entry, err error) {
	// @ fold entryBuffer(nil)
	// @ unfold d.dirState(closed)
	if fssupport.NilContext(ctx) {
		// @ fold d.dirState(closed)
		return nil, gofs.ErrInvalidOptions
	}
	if d.h == 0 {
		// @ fold d.dirState(closed)
		return nil, gofs.ErrClosed
	}
	out = backend.EmptyEntries()
	// @ fold entryBuffer(out)
	// @ fold spareEntries(out)
	limit := maxEntries
	if limit > 128 {
		limit = 128
	}
	// @ invariant acc(d) && d.h != 0 && winRecords(d.buf, d.pending)
	// @ invariant entryBuffer(out) && spareEntries(out) && out != nil
	// @ invariant limit > 0 ==> len(out) <= limit
	for d.terminal == nil && (limit <= 0 || len(out) < limit) {
		if err := ctx.Err(); err != nil {
			path := d.path
			// @ fold d.dirState(closed)
			if limit > 0 && len(out) > 0 {
				return out, nil
			}
			return out, backend.ContextError(ctx, "ReadDir", path, err)
		}
		entry, err := d.next()
		if err != nil {
			d.terminal = err
			if err != io.EOF {
				d.terminal = winFailure("ReadDir", d.path, err, false)
			}
		} else if entry.Name.IsValid() {
			out, err = reserveLocalEntries(out, 1)
			if err != nil {
				d.terminal = &gofs.OpError{Op: "ReadDir", Path: d.path, Stage: "collect", Effect: gofs.EffectNone, Err: err}
			} else {
				out[len(out)-1] = entry
				// @ fold ownedEntry(&out[len(out)-1])
				// @ fold entryBuffer(out)
			}
		}
	}
	err = d.terminal
	// @ fold d.dirState(closed)
	if limit > 0 && len(out) > 0 || limit <= 0 && err == io.EOF {
		return out, nil
	}
	return out, err
}
