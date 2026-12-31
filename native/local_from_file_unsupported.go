//go:build !linux && (!darwin || ios)

package native

import (
	"os"

	"github.com/asciimoth/gofs"
)

// @ ensures view == nil && err != nil && isComparable(err)
// @ ensures dir == nil ==> err == ErrInvalidOptions
// @ ensures dir != nil ==> err == ErrNotSupported

// OpenLocalFromFile leaves dir with the caller and returns ErrNotSupported
// on this platform. A nil file gives ErrInvalidOptions.
func OpenLocalFromFile(dir *os.File, opts LocalOptions) (view gofs.FS, err error) {
	// @ establishUnsupportedSentinels()
	if dir == nil {
		return nil, gofs.ErrInvalidOptions
	}
	return nil, gofs.ErrNotSupported
}
