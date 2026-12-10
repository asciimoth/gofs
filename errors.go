package gofs

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
)

// Portable codes identify conditions established at an operation boundary.
var (
	// ErrInvalidPath reports an invalid virtual path.
	ErrInvalidPath = errors.New("invalid path")
	// ErrInvalidName reports an invalid or unrepresentable component.
	ErrInvalidName = errors.New("invalid name")
	// ErrInvalidLink reports a forbidden or unrepresentable link target.
	ErrInvalidLink = errors.New("invalid link target")
	// ErrInvalidOptions reports a malformed operation argument.
	ErrInvalidOptions = errors.New("invalid options")
	// ErrNotExist reports a missing required entry.
	ErrNotExist = fs.ErrNotExist
	// ErrExist reports an occupied slot where vacancy was required.
	ErrExist = fs.ErrExist
	// ErrNotDir reports a non-directory where a directory was required.
	ErrNotDir = errors.New("not a directory")
	// ErrIsDir reports a directory where a non-directory was required.
	ErrIsDir = errors.New("is a directory")
	// ErrNotEmpty reports a directory that must be empty.
	ErrNotEmpty = errors.New("directory not empty")
	// ErrNotSymlink reports an existing entry that is not a symlink.
	ErrNotSymlink = errors.New("not a symbolic link")
	// ErrSameFile reports confirmed identity of copy source and destination.
	ErrSameFile = errors.New("same file")
	// ErrSymlink reports a link encountered during a no-follow operation.
	ErrSymlink = errors.New("symbolic link encountered")
	// ErrSymlinkLoop reports exhaustion of the link expansion budget.
	ErrSymlinkLoop = errors.New("symbolic link hop limit exceeded")
	// ErrEscape reports an attempted traversal outside the bound root.
	ErrEscape = errors.New("path escapes root")
	// ErrPermission reports denial by authority or policy.
	ErrPermission = fs.ErrPermission
	// ErrNotSupported reports a guarantee the receiver cannot provide.
	ErrNotSupported = errors.ErrUnsupported
	// ErrCrossDevice reports a rename across mount instances.
	ErrCrossDevice = errors.New("cross-device rename")
	// ErrConflict reports a confirmed change that defeated an operation guard.
	ErrConflict = errors.New("conflicting change")
	// ErrLocked reports a refused lock acquisition due to existing ownership.
	ErrLocked = errors.New("already locked")
	// ErrClosed reports an operation on a closed receiver.
	ErrClosed = fs.ErrClosed
)

// Effect describes what a failed operation changed on its public target.
type Effect uint8

const (
	EffectUnknown Effect = iota // The outcome on the target remains uncertain.
	EffectNone                  // The operation made no change to the target.
	EffectPartial               // Some requested changes are confirmed and others did not occur.
	EffectApplied               // The requested change occurred before failure.
)

// OpError describes a failed public operation. Code is nil or a documented
// sentinel safe to compare by value that describes the whole call. Err
// retains the underlying cause, which can be a join of multiple errors.
type OpError struct {
	Op, Stage     string // Public operation and failing step.
	Path, NewPath Path   // Operands in caller order.
	Component     Path   // Failing virtual prefix, if known.
	Code          error
	Effect        Effect
	Err           error
}

// Error formats the operation, virtual operands and available failure details.
func (e *OpError) Error() string {
	if e == nil {
		return "<nil *gofs.OpError>"
	}
	var parts []string
	if e.Op != "" {
		parts = append(parts, e.Op)
	}
	for _, p := range []Path{e.Path, e.NewPath} {
		if p.IsValid() {
			parts = append(parts, p.Display())
		}
	}
	if e.Component.IsValid() {
		parts = append(parts, "at "+e.Component.Display())
	}
	if e.Stage != "" {
		parts = append(parts, e.Stage)
	}
	if e.Code != nil {
		parts = append(parts, fmt.Sprint(e.Code))
	}
	if e.Err != nil && !e.Is(e.Err) {
		parts = append(parts, fmt.Sprint(e.Err))
	}
	if len(parts) == 0 {
		return "filesystem operation failed"
	}
	return strings.Join(parts, ": ")
}

// Is matches the explicit code by identity. [errors.Is] also explores the cause.
func (e *OpError) Is(target error) bool {
	return e != nil && e.Code != nil && target != nil &&
		reflect.ValueOf(e.Code).Comparable() && reflect.ValueOf(target).Comparable() &&
		e.Code == target
}

// Unwrap returns the original cause for use with [errors.Is] and [errors.As].
func (e *OpError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Classify follows single-cause wrappers and one-child joins. The first
// OpError determines the result. A core sentinel reached through that chain
// yields its code and EffectNone. A join with multiple children needs an
// enclosing OpError to classify the call. A nil input, an unrecognized leaf,
// or an OpError with an uncomparable code or invalid effect yields
// (nil, EffectUnknown).
// Unwrap methods along the chain must be safe to call and form a finite,
// stable chain.
func Classify(err error) (code error, effect Effect) {
	for err != nil {
		switch e := err.(type) {
		case *OpError:
			if e == nil || e.Effect > EffectApplied || (e.Code != nil && !reflect.ValueOf(e.Code).Comparable()) {
				return nil, EffectUnknown
			}
			return e.Code, e.Effect
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		case interface{ Unwrap() []error }:
			causes := e.Unwrap()
			if len(causes) != 1 {
				return nil, EffectUnknown
			}
			err = causes[0]
		default:
			switch err {
			case ErrInvalidPath, ErrInvalidName, ErrInvalidLink, ErrInvalidOptions,
				ErrNotExist, ErrExist, ErrNotDir, ErrIsDir, ErrNotEmpty, ErrNotSymlink,
				ErrSameFile, ErrSymlink, ErrSymlinkLoop, ErrEscape, ErrPermission,
				ErrNotSupported, ErrCrossDevice, ErrConflict, ErrLocked, ErrClosed:
				return err, EffectNone
			}
			return nil, EffectUnknown
		}
	}
	return nil, EffectUnknown
}
