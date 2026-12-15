package gofs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"golang.org/x/sys/windows"
)

func (v *winView) Readlink(ctx context.Context, p Path) (LinkTarget, error) {
	var target LinkTarget
	err := v.run(ctx, "Readlink", p, Path{}, false, func(w *winWalk) error {
		if p.IsRoot() {
			return ErrNotSymlink
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		if s.name == "" {
			return ErrNotSymlink
		}
		h, err := winExisting(s.h, s.name, 0, winShare)
		if err != nil {
			return err
		}
		w.hold(h)
		kind, err := winType(h)
		if err != nil {
			return err
		}
		if kind != KindSymlink {
			return ErrNotSymlink
		}
		buf := make([]byte, winReparseMax)
		var n uint32
		err = windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &buf[0], uint32(len(buf)), &n, nil)
		if err != nil {
			return winHandleError("FSCTL_GET_REPARSE_POINT", err, false)
		}
		data, ok := winQueryBytes(buf, uint64(n))
		if !ok {
			return ErrNotSupported
		}
		target, err = winReadLink(data)
		return err
	})
	if err != nil {
		return LinkTarget{}, err
	}
	return target, nil
}

func (v *winView) CreateSymlink(ctx context.Context, p Path, target LinkTarget, opts SymlinkOptions) error {
	if err := opts.Security.Validate(); err != nil {
		return err
	}
	return v.run(ctx, "CreateSymlink", p, Path{}, true, func(w *winWalk) error {
		if p.IsRoot() {
			return ErrExist
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		data, err := winLinkData(target.raw)
		if err != nil {
			return err
		}
		if err = s.requireVacant(w.op); err != nil {
			return err
		}
		if err = w.check(); err != nil {
			return err
		}
		return w.publishLink(s, data, opts)
	})
}

// Build the reparse point under an unpredictable sibling name, with the
// final creation descriptor and no sharing. Only a no-replace rename can
// expose it at the requested name. Cleanup always uses the held handle.
func (w *winWalk) publishLink(dest winSlot, data []byte, opts SymlinkOptions) error {
	// A volume without reparse support may also lack the disposition
	// operation needed to discard a failed staging file.
	if !dest.canReparse {
		return ErrNotSupported
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := dest
	tmp.name = ".gofs-" + hex.EncodeToString(nonce[:])
	if err := winName(tmp.name, tmp.limit); err != nil {
		return ErrNotSupported
	}
	req := winRequest{access: windows.FILE_GENERIC_WRITE | windows.DELETE, options: windows.FILE_NON_DIRECTORY_FILE}
	if opts.Directory {
		req.options = windows.FILE_DIRECTORY_FILE
	}
	h, err := tmp.create(opts.Security, req)
	if err != nil {
		// A collision here concerns the temporary name, not the destination.
		if winCode(err) == ErrExist {
			return &OpError{Stage: "stage link", Code: ErrConflict, Effect: EffectNone, Err: winCause(err)}
		}
		return winHandleError("stage link", err, false)
	}
	w.hold(h)
	var n uint32
	err = windows.DeviceIoControl(h, windows.FSCTL_SET_REPARSE_POINT, &data[0], uint32(len(data)), nil, 0, &n, nil)
	err = winHandleError("FSCTL_SET_REPARSE_POINT", err, false)
	if err == nil {
		err = w.check()
	}
	if err == nil {
		// A claim during staging can be a regular file or a new alias.
		// Recheck both kinds before submission. Only the native no-replace
		// flag protects against a claim after this last observation.
		err = dest.requireVacant(w.op)
	}
	if err == nil {
		err = w.check()
	}
	if err == nil {
		err = winFailure(w.op, w.path, winRename(h, dest, false), true)
		if err == nil {
			w.applied = true
			return nil
		}
		if _, effect := Classify(err); effect != EffectNone {
			return err // Publication may have succeeded.
		}
	}
	if cleanup := tmp.deleteOnClose(h); cleanup != nil {
		return &OpError{Op: w.op, Path: w.path, Stage: "discard staged link", Effect: EffectNone, Err: errors.Join(err, winCause(cleanup))}
	}
	return err
}
