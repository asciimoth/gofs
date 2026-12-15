package gofs

import (
	"context"

	"golang.org/x/sys/windows"
)

func (v *winView) OpenDir(ctx context.Context, p Path) (Dir, error) {
	var dir Dir
	err := v.run(ctx, "OpenDir", p, Path{}, false, func(w *winWalk) error {
		if v.drives != nil && p.IsRoot() {
			entries := make([]Entry, 0, len(v.drives))
			for letter := byte('A'); letter <= 'Z'; letter++ {
				if _, ok := v.drives[letter]; ok {
					entries = append(entries, Entry{Name: Name{"disk" + string(letter)}, Info: Info{Kind: KindDirectory, MountProtected: true}})
				}
			}
			dir = &memoryDir{entries: entries, path: p}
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
