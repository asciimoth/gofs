package gofs

import "context"

// @ requires ErrInvalidOptions != nil && ErrClosed != nil && ErrPermission != nil
// @ ensures err == nil ==> ctx != nil && live && allowed
func checkFile(ctx context.Context, op string, p Path, live, allowed bool) (err error) {
	if nilContext(ctx) {
		return ErrInvalidOptions
	}
	if !live {
		return ErrClosed
	}
	if !allowed {
		return ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return contextError(ctx, op, p, err)
	}
	return nil
}
