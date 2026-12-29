package mem

import (
	"context"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(path.value) > 0
// @ ensures err == nil ==> d != nil && d.dirState(false)
// @ ensures err != nil ==> d == nil
func (v *memoryFS) OpenDir(ctx context.Context, path gofs.Path /*@ , ghost q perm @*/) (d gofs.Dir, err error) {
	entries, err := v.directorySnapshot(ctx, path) // @ with: q
	if err != nil {
		return nil, err
	}
	d = backend.NewSnapshotDir(path, entries)
	return d, nil
}
