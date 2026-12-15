package gofs

import (
	"context"

	"golang.org/x/sys/windows"
)

func (v *winView) Open(ctx context.Context, p Path, opts OpenOptions) (File, error) {
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	var h windows.Handle
	err := v.run(ctx, "Open", p, Path{}, opts.Create, func(w *winWalk) error {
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
			return ErrNotSupported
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
	return &winFile{h: h, path: p, read: opts.readable(), write: opts.Write, appendMode: opts.Append}, nil
}

func winOccupied(exclusive bool) error {
	if exclusive {
		return ErrExist
	}
	return ErrIsDir
}

func (w *winWalk) openFile(s winSlot, opts OpenOptions) (windows.Handle, error) {
	access := uint32(windows.FILE_READ_ATTRIBUTES)
	if opts.readable() {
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
		} else if !opts.Security.Equal(CreateSecurity{}) {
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
			if err = winRequire(h, KindFile); err != nil {
				return h, &OpError{Op: w.op, Path: w.path, Effect: EffectApplied, Err: err}
			}
			return h, nil
		}
		err = winCreateFailure(w.op, w.path, err)
		if opts.Exclusive || winCode(err) != ErrExist {
			return 0, err
		}
	}
	return 0, ErrConflict
}

// Inspect before acquiring data rights and check again on the actual
// handle. A replacement regular file may win. No overwrite disposition
// is ever used, so even a substituted reparse point cannot be truncated.
func (w *winWalk) existingFile(s winSlot, access uint32, truncate bool) (windows.Handle, error) {
	pin, err := winExisting(s.h, s.name, 0, winShare)
	if err != nil {
		return 0, err
	}
	err = winRequire(pin, KindFile)
	if err = winCloseError(w.op, w.path, err, windows.CloseHandle(pin), false); err != nil {
		return 0, err
	}
	h, err := winExisting(s.h, s.name, access, winShare)
	if err != nil {
		return 0, err
	}
	if err = winRequire(h, KindFile); err != nil {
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
