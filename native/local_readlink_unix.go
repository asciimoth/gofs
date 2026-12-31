//go:build linux || (darwin && !ios)

package native

import (
	"math"
	"os"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// A full buffer may be a truncated result. Only return bytes from the
// final call, including if a Darwin entry changed between calls.
//
// @ requires fd != nil && len(name) < localPathMax
func readLocalLink(fd *os.File, name string) (gofs.LinkTarget, error) {
	// @ invariant 0 < size && size <= maxPathLen
	for size := 256; ; size *= 2 {
		buf, ok := fssupport.AllocateText(size)
		if !ok {
			return gofs.LinkTarget{}, gofs.ErrInvalidLink
		}
		n, err := localReadlink(fd, name, buf)
		if err != nil {
			return gofs.LinkTarget{}, err
		}
		if n < 0 || n > size {
			return gofs.LinkTarget{}, syscall.EIO
		}
		if n < size {
			raw, ok := fssupport.CopyText(buf[:n])
			if !ok {
				return gofs.LinkTarget{}, gofs.ErrInvalidLink
			}
			return gofs.NewLinkTarget(raw), nil
		}
		if size > math.MaxInt/2 {
			return gofs.LinkTarget{}, gofs.ErrInvalidLink
		}
	}
}
