package gofs

import (
	"errors"
	"io/fs"
	"reflect"
)

// Portable codes identify conditions established at an operation boundary.
var (
	// ErrInvalidPath reports an invalid virtual or host path.
	ErrInvalidPath = errors.New(invalidPathText)
	// ErrInvalidName reports an invalid or unrepresentable component.
	ErrInvalidName = errors.New(invalidNameText)
	// ErrNameTooLong reports a backend length limit on a component or path.
	ErrNameTooLong = errors.New("name too long")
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

// Gobra does not model structural interface cases in a Go type switch.
func errorWrappers(err error) (singleUnwrapper, multiUnwrapper) {
	switch e := err.(type) {
	case singleUnwrapper:
		return e, nil
	case multiUnwrapper:
		return nil, e
	default:
		return nil, nil
	}
}

func sameErrorType(a, b error) bool {
	return reflect.TypeOf(a) == reflect.TypeOf(b)
}

func comparableError(err error) bool {
	return err != nil && comparableValue(reflect.ValueOf(err))
}

// Check the type even for an empty array: it can have a non-comparable
// element type without containing any non-comparable values to inspect.
// Interface fields need the same check on their dynamic values.
func comparableValue(v reflect.Value) bool {
	if !v.Type().Comparable() {
		return false
	}
	switch v.Kind() {
	case reflect.Interface:
		return v.IsNil() || comparableValue(v.Elem())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !comparableValue(v.Field(i)) {
				return false
			}
		}
	case reflect.Array:
		// A comparable zero-sized element cannot contain an interface
		// value. Even a very long array then needs no element checks.
		if v.Type().Elem().Size() == 0 {
			return true
		}
		switch v.Type().Elem().Kind() {
		case reflect.Interface, reflect.Struct, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				if !comparableValue(v.Index(i)) {
					return false
				}
			}
		}
	}
	return true
}
