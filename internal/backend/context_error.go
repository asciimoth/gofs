package backend

import (
	"context"
	"errors"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// @ requires ctx != nil
// @ ensures failure != nil && isComparable(failure)
func ContextError(ctx context.Context, op string, path gofs.Path, err error) (failure error) {
	if cause := context.Cause(ctx); cause != nil && !fssupport.SameError(cause, err) {
		err = errors.Join(err, cause)
	}
	return &gofs.OpError{Op: op, Path: path, Stage: "context", Effect: gofs.EffectNone, Err: err}
}
