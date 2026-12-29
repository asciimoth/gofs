package gofs

import (
	"errors"
	"io/fs"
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
