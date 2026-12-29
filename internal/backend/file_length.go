package backend

import (
	"context"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires ErrInvalidOptions != nil && ErrClosed != nil && ErrPermission != nil
// @ ensures err == nil ==> ctx != nil && live && allowed
func CheckFile(ctx context.Context, op string, p gofs.Path, live, allowed bool) (err error) {
	if fssupport.NilContext(ctx) {
		return gofs.ErrInvalidOptions
	}
	if !live {
		return gofs.ErrClosed
	}
	if !allowed {
		return gofs.ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return ContextError(ctx, op, p, err)
	}
	return nil
}
