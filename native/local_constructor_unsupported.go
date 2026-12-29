//go:build !linux && !windows

package native

import "github.com/asciimoth/gofs"

// OpenLocal returns ErrNotSupported on platforms without a native backend.
func OpenLocal(root string, opts LocalOptions) (gofs.FS, error) {
	return nil, gofs.ErrNotSupported
}
