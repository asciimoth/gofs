package native

import (
	"context"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

func (v *winView) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	var h windows.Handle
	err := v.run(ctx, "Open", p, gofs.Path{}, opts.Create, func(w *winWalk) error {
		if p.IsRoot() {
			return winOccupied(opts.Exclusive)
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		if s.name == "" {
			return winOccupied(opts.Exclusive)
		}
		if opts.Coherent || opts.Append && !s.localNTFS {
			return gofs.ErrNotSupported
		}
		h, err = w.openFile(s, opts)
		return err
	})
	if err != nil {
		if h != 0 {
			err = winCloseError("Open", p, err, windows.CloseHandle(h), false)
		}
		return nil, err
	}
	return &winFile{h: h, path: p, read: opts.Readable(), write: opts.Write, appendMode: opts.Append}, nil
}

func winOccupied(exclusive bool) error {
	if exclusive {
		return gofs.ErrExist
	}
	return gofs.ErrIsDir
}

func (w *winWalk) openFile(s winSlot, opts gofs.OpenOptions) (windows.Handle, error) {
	access := uint32(windows.FILE_READ_ATTRIBUTES)
	if opts.Readable() {
		access |= windows.FILE_READ_DATA
	}
	if opts.Write {
		access |= windows.FILE_WRITE_DATA
	}
	for range 16 {
		if err := w.check(); err != nil {
			return 0, err
		}
		if !opts.Exclusive {
			h, err := w.existingFile(s, access, opts.Truncate)
			if h != 0 || !opts.Create || !winMissingLeaf(err) {
				return h, err
			}
		} else if !opts.Security.Equal(gofs.CreateSecurity{}) {
			// A policy that only applies to a new file cannot mask a
			// collision. FILE_CREATE still enforces vacancy at insertion.
			if err := s.requireVacant(w.op); err != nil {
				return 0, err
			}
		}
		if err := w.check(); err != nil {
			return 0, err
		}
		h, err := s.create(opts.Security, winRequest{access: access, share: winShare, options: windows.FILE_NON_DIRECTORY_FILE})
		if err == nil {
			w.applied = true
			if err = winRequire(h, gofs.KindFile); err != nil {
				return h, &gofs.OpError{Op: w.op, Path: w.path, Effect: gofs.EffectApplied, Err: err}
			}
			return h, nil
		}
		err = winCreateFailure(w.op, w.path, err)
		if opts.Exclusive || winCode(err) != gofs.ErrExist {
			return 0, err
		}
	}
	return 0, gofs.ErrConflict
}

// Inspect before acquiring data rights and check again on the actual
// handle. A replacement regular file may win. No overwrite disposition
// is ever used, so even a substituted reparse point cannot be truncated.
func (w *winWalk) existingFile(s winSlot, access uint32, truncate bool) (windows.Handle, error) {
	pin, err := winExisting(s.h, s.name, 0, winShare)
	if err != nil {
		return 0, err
	}
	err = winRequire(pin, gofs.KindFile)
	if err = winCloseError(w.op, w.path, err, windows.CloseHandle(pin), false); err != nil {
		return 0, err
	}
	h, err := winExisting(s.h, s.name, access, winShare)
	if err != nil {
		return 0, err
	}
	if err = winRequire(h, gofs.KindFile); err != nil {
		return h, err
	}
	if truncate {
		if err = w.check(); err != nil {
			return h, err
		}
		err = winResize(h, 0)
		w.applied = err == nil
		return h, winFailure(w.op, w.path, err, true)
	}
	return h, nil
}
