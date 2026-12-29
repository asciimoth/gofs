package native

import (
	"context"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

func (v *winView) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	var dir gofs.Dir
	err := v.run(ctx, "OpenDir", p, gofs.Path{}, false, func(w *winWalk) error {
		if v.drives != nil && p.IsRoot() {
			entries := make([]gofs.Entry, 0, len(v.drives))
			for letter := byte('A'); letter <= 'Z'; letter++ {
				if _, ok := v.drives[letter]; ok {
					entries = append(entries, gofs.Entry{Name: gofs.MustName("disk" + string(letter)), Info: gofs.Info{Kind: gofs.KindDirectory, MountProtected: true}})
				}
			}
			dir = backend.NewSnapshotDir(p, entries)
			return nil
		}
		s, err := w.slot(p)
		if err != nil {
			return err
		}
		h, err := s.directory(s.name, windows.FILE_LIST_DIRECTORY, winShare)
		if err == nil {
			s.h = h
			dir = &winDir{winBinding: s.winBinding, path: p}
		}
		return err
	})
	if err != nil {
		if dir != nil {
			err = winCloseError("OpenDir", p, err, dir.Close(), false)
		}
		return nil, err
	}
	return dir, nil
}
