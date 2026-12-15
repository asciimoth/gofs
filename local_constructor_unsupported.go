//go:build !linux && !windows

package gofs

// OpenLocal returns ErrNotSupported on platforms without a native backend.
func OpenLocal(root string, opts LocalOptions) (FS, error) {
	return nil, ErrNotSupported
}
