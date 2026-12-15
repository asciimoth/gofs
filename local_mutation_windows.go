package gofs

import (
	"context"
	"io"

	"golang.org/x/sys/windows"
)

func (v *winView) Mkdir(ctx context.Context, p Path, security CreateSecurity) error {
	if err := security.Validate(); err != nil {
		return err
	}
	return v.run(ctx, "Mkdir", p, Path{}, true, func(w *winWalk) error {
		if p.IsRoot() {
			return ErrExist
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		if !security.Equal(CreateSecurity{}) {
			if err := s.requireVacant(w.op); err != nil {
				return err
			}
		}
		if err = w.check(); err != nil {
			return err
		}
		h, err := s.create(security, winRequest{access: windows.FILE_READ_ATTRIBUTES, share: winShare, options: windows.FILE_DIRECTORY_FILE})
		if err != nil {
			return winCreateFailure(w.op, p, err)
		}
		w.hold(h)
		w.applied = true
		return nil
	})
}

func (s winSlot) requireVacant(op string) error {
	// Occupancy needs no descriptor or metadata query.
	h, err := winExisting(s.h, s.name, 0, winShare)
	if err == nil {
		return winCloseError(op, Path{}, ErrExist, windows.CloseHandle(h), false)
	}
	if winMissingLeaf(err) {
		return nil
	}
	return err
}

func (v *winView) Remove(ctx context.Context, p Path) error {
	return v.run(ctx, "Remove", p, Path{}, true, func(w *winWalk) (err error) {
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		// Classic deletion waits for other opens. Refuse competing data
		// handles before marking the entry for deletion.
		share := uint32(winGuard)
		if s.legacyUnlinkRename() {
			share = 0
		}
		h, err := winExisting(s.h, s.name, windows.DELETE, share)
		if err != nil {
			return err
		}
		defer func() { err = w.finishRemoval(s, err, windows.CloseHandle(h)) }()
		if err = w.check(); err != nil {
			return err
		}
		return winFailure(w.op, p, s.deleteOnClose(h), true)
	})
}

func (w *winWalk) finishRemoval(s winSlot, prior, closeErr error) error {
	if prior != nil {
		return winCloseError(w.op, w.path, prior, closeErr, false)
	}
	if closeErr != nil {
		return &OpError{Op: w.op, Path: w.path, Stage: "deleting close", Effect: EffectUnknown, Err: closeErr}
	}
	// Attribute-only opens can bypass share checks and delay classic
	// deletion. Inspect the held parent once. Never delete a new occupant.
	if s.legacyUnlinkRename() {
		if err := s.requireVacant(w.op); err != nil {
			return &OpError{Op: w.op, Path: w.path, Stage: "verify removal", Effect: EffectUnknown, Err: winCause(err)}
		}
	}
	w.applied = true
	return nil
}

// These comparisons are internal to one bound drive and use overlapping
// handles. They do not establish a portable volume identity.
func winSameFile(a, b windows.Handle) (bool, error) {
	var x, y [24]byte // FILE_ID_INFO: volume serial and the full 128-bit ID
	if err := windows.GetFileInformationByHandleEx(a, windows.FileIdInfo, &x[0], uint32(len(x))); err != nil {
		return false, winHandleError("FileIdInfo", err, false)
	}
	if err := windows.GetFileInformationByHandleEx(b, windows.FileIdInfo, &y[0], uint32(len(y))); err != nil {
		return false, winHandleError("FileIdInfo", err, false)
	}
	return x == y, nil
}

func (v *winView) Rename(ctx context.Context, from, to Path, opts RenameOptions) error {
	return v.run(ctx, "Rename", from, to, true, func(w *winWalk) error {
		_, _, a, err := w.route(from)
		if err != nil {
			return err
		}
		_, _, b, err := w.route(to)
		if err != nil {
			return err
		}
		if a != b {
			return ErrCrossDevice
		}
		source, err := w.slot(from)
		if err != nil {
			return err
		}
		src, err := winExisting(source.h, source.name, windows.DELETE, winGuard)
		if err != nil {
			return err
		}
		w.hold(src)
		if from == to {
			return nil
		}
		kind, err := winType(src)
		if err != nil {
			return err
		}
		first := len(w.guards)
		dest, err := w.slot(to)
		if err != nil {
			return err
		}
		move, err := w.checkDestination(src, kind, dest, w.guards[first:], opts.Replace)
		if err != nil || !move {
			return err
		}
		if err = w.check(); err != nil {
			return err
		}
		err = winRename(src, dest, opts.Replace)
		w.applied = err == nil
		return winFailure(w.op, from, err, true)
	})
}

// checkDestination distinguishes an authorized alias no-op from a move.
// Check vacancy before ancestry: an occupied descendant wins for no-replace.
// This observation cannot reserve the destination. The rename itself must
// still carry the caller's replacement policy.
func (w *winWalk) checkDestination(src windows.Handle, kind Kind, dest winSlot, ancestors []windows.Handle, replace bool) (move bool, err error) {
	existing, err := winExisting(dest.h, dest.name, 0, winShare)
	if err == nil {
		defer func() {
			err = winCloseError(w.op, w.path, err, windows.CloseHandle(existing), false)
		}()
		if !replace {
			return false, ErrExist
		}
	} else if !winMissingLeaf(err) {
		return false, err
	}
	if kind == KindDirectory {
		for _, h := range ancestors {
			same, err := winSameFile(src, h)
			if err != nil {
				return false, err
			}
			if same {
				return false, ErrInvalidPath
			}
		}
	}
	if existing == 0 {
		return true, nil
	}
	same, err := winSameFile(src, existing)
	if err != nil || same {
		return false, err
	}
	target, err := winType(existing)
	if err != nil {
		return false, err
	}
	switch {
	case kind == KindDirectory && target != KindDirectory:
		return false, ErrNotDir
	case kind != KindDirectory && target == KindDirectory:
		return false, ErrIsDir
	case kind == KindDirectory:
		return false, w.directoryCollision(existing)
	}
	return true, nil
}

// Windows cannot replace an existing directory in one rename. Distinguish
// a nonempty destination without deleting it or reopening its old name.
func (w *winWalk) directoryCollision(h windows.Handle) error {
	list, err := (winBinding{h: h}).directory("", windows.FILE_LIST_DIRECTORY, winShare)
	if err != nil {
		return err
	}
	w.hold(list)
	buf := make([]byte, winDirBufferSize)
	for {
		if err = w.check(); err != nil {
			return err
		}
		data, err := winQueryDir(list, buf)
		if err == io.EOF {
			return ErrNotSupported
		}
		if err != nil {
			return err
		}
		for len(data) > 0 {
			name, rest, err := winDirRecord(data)
			if err != nil {
				return err
			}
			if name != "." && name != ".." {
				return ErrNotEmpty
			}
			data = rest
		}
	}
}
