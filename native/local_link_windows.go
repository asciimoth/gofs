package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

func (v *winView) Readlink(ctx context.Context, p gofs.Path) (gofs.LinkTarget, error) {
	var target gofs.LinkTarget
	err := v.run(ctx, "Readlink", p, gofs.Path{}, false, func(w *winWalk) error {
		if p.IsRoot() {
			return gofs.ErrNotSymlink
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		if s.name == "" {
			return gofs.ErrNotSymlink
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
		if kind != gofs.KindSymlink {
			return gofs.ErrNotSymlink
		}
		buf := make([]byte, winReparseMax)
		var n uint32
		err = windows.DeviceIoControl(h, windows.FSCTL_GET_REPARSE_POINT, nil, 0, &buf[0], uint32(len(buf)), &n, nil)
		if err != nil {
			return winHandleError("FSCTL_GET_REPARSE_POINT", err, false)
		}
		data, ok := winQueryBytes(buf, uint64(n))
		if !ok {
			return gofs.ErrNotSupported
		}
		target, err = winReadLink(data)
		return err
	})
	if err != nil {
		return gofs.LinkTarget{}, err
	}
	return target, nil
}

func (v *winView) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, opts gofs.SymlinkOptions) error {
	if err := opts.Security.Validate(); err != nil {
		return err
	}
	return v.run(ctx, "CreateSymlink", p, gofs.Path{}, true, func(w *winWalk) error {
		if p.IsRoot() {
			return gofs.ErrExist
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		data, err := winLinkData(target.String())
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
func (w *winWalk) publishLink(dest winSlot, data []byte, opts gofs.SymlinkOptions) error {
	// A volume without reparse support may also lack the disposition
	// operation needed to discard a failed staging file.
	if !dest.canReparse {
		return gofs.ErrNotSupported
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	tmp := dest
	tmp.name = ".gofs-" + hex.EncodeToString(nonce[:])
	if err := winName(tmp.name, tmp.limit); err != nil {
		return gofs.ErrNotSupported
	}
	req := winRequest{access: windows.FILE_GENERIC_WRITE | windows.DELETE, options: windows.FILE_NON_DIRECTORY_FILE}
	if opts.Directory {
		req.options = windows.FILE_DIRECTORY_FILE
	}
	h, err := tmp.create(opts.Security, req)
	if err != nil {
		// A collision here concerns the temporary name, not the destination.
		if winCode(err) == gofs.ErrExist {
			return &gofs.OpError{Stage: "stage link", Code: gofs.ErrConflict, Effect: gofs.EffectNone, Err: winCause(err)}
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
		if _, effect := gofs.Classify(err); effect != gofs.EffectNone {
			return err // Publication may have succeeded.
		}
	}
	if cleanup := tmp.deleteOnClose(h); cleanup != nil {
		return &gofs.OpError{Op: w.op, Path: w.path, Stage: "discard staged link", Effect: gofs.EffectNone, Err: errors.Join(err, winCause(cleanup))}
	}
	return err
}
