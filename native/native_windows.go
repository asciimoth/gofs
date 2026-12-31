package native

import (
	"errors"
	"io"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/asciimoth/gofs"
)

const (
	winShare    = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	winGuard    = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	winTraverse = windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES
)

// A nonzero parent always receives one validated component. An empty
// relative name reopens the parent itself with an independent file object.
// All calls are synchronous, including operations on directory handles.
type winRequest struct {
	access, share, disposition, options uint32
	security                            *windows.SECURITY_DESCRIPTOR
}

// Count the encoded bytes before narrowing. MaximumLength includes the
// terminating NUL. The x/sys version used with Go 1.22 can silently
// truncate oversized names in NewNTUnicodeString (GO-2026-5024).
func winObjectName(name string) (*windows.NTUnicodeString, error) {
	wide, err := windows.UTF16FromString(name)
	if err != nil {
		return nil, err
	}
	if len(wide) > math.MaxUint16/2 {
		return nil, windows.STATUS_NAME_TOO_LONG
	}
	size := uint16(2 * len(wide))
	return &windows.NTUnicodeString{Length: size - 2, MaximumLength: size, Buffer: &wide[0]}, nil
}

func winOpenAt(parent windows.Handle, name string, req winRequest) (windows.Handle, error) {
	text, err := winObjectName(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{
		RootDirectory: parent, ObjectName: text, Attributes: windows.OBJ_CASE_INSENSITIVE,
		SecurityDescriptor: req.security,
	}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var h windows.Handle
	err = windows.NtCreateFile(&h, req.access|windows.SYNCHRONIZE, &oa, &windows.IO_STATUS_BLOCK{}, nil,
		windows.FILE_ATTRIBUTE_NORMAL, req.share, req.disposition,
		req.options|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	if err != nil {
		return 0, err
	}
	return h, nil
}

func winExisting(parent windows.Handle, name string, access, share uint32) (windows.Handle, error) {
	h, err := winOpenAt(parent, name, winRequest{access: access | windows.FILE_READ_ATTRIBUTES, share: share, disposition: windows.FILE_OPEN})
	if name == "" {
		// Reopening the bound directory does not look up a child name.
		err = winHandleError("reopen directory", err, false)
	}
	return h, err
}

func winDup(h windows.Handle) (windows.Handle, error) {
	var dup windows.Handle
	proc := windows.CurrentProcess()
	err := windows.DuplicateHandle(proc, h, proc, &dup, 0, false, windows.DUPLICATE_SAME_ACCESS)
	return dup, winHandleError("DuplicateHandle", err, false)
}

// FILE_ID_INFO consists of the volume serial number and the full file ID.
// Only equality matters, so compare the bytes without decoding either field.
const winFileIDSize = 8 + 16

func winFileID(h windows.Handle) ([winFileIDSize]byte, error) {
	var storage [winFileIDSize + winAlignMask]byte
	buf := winAlign(storage[:])
	err := windows.GetFileInformationByHandleEx(h, windows.FileIdInfo, &buf[0], uint32(len(buf)))
	return [winFileIDSize]byte(buf), winHandleError("FileIdInfo", err, false)
}

func winType(h windows.Handle) (gofs.Kind, error) {
	t, err := windows.GetFileType(h)
	if err != nil {
		return gofs.KindUnknown, winHandleError("GetFileType", err, false)
	}
	if t != windows.FILE_TYPE_DISK {
		return gofs.KindOther, nil
	}
	var tag struct{ Attributes, Tag uint32 }
	err = windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&tag)), uint32(unsafe.Sizeof(tag)))
	if err != nil {
		return gofs.KindUnknown, winHandleError("FileAttributeTagInfo", err, false)
	}
	return winKind(tag.Attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0, tag.Attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0, tag.Tag), nil
}

func winRequire(h windows.Handle, want gofs.Kind) error {
	kind, err := winType(h)
	if err != nil || kind == want {
		return err
	}
	if kind == gofs.KindSymlink {
		return gofs.ErrSymlink
	}
	if want == gofs.KindDirectory {
		return gofs.ErrNotDir
	}
	if kind == gofs.KindDirectory {
		return gofs.ErrIsDir
	}
	return gofs.ErrNotSupported
}

// Only a failed lookup of the leaf itself establishes vacancy. A missing
// parent path also maps to ErrNotExist for callers, but cannot justify an
// insertion, a skipped directory record or a successful deletion check.
// Test the raw lookup result, never a wrapped failure from a later stage.
func winMissingLeaf(err error) bool {
	switch err {
	case windows.STATUS_NO_SUCH_FILE, windows.STATUS_OBJECT_NAME_NOT_FOUND, windows.ERROR_FILE_NOT_FOUND:
		return true
	}
	return false
}

// Classify NT calls before projecting to Win32. Unrelated statuses such
// as STATUS_DELETE_PENDING can also project to ERROR_ACCESS_DENIED.
func winCode(err error) error {
	if winMissingLeaf(err) {
		return gofs.ErrNotExist
	}
	switch err {
	case windows.STATUS_OBJECT_PATH_NOT_FOUND, windows.ERROR_PATH_NOT_FOUND:
		return gofs.ErrNotExist
	case windows.STATUS_OBJECT_NAME_COLLISION, windows.ERROR_ALREADY_EXISTS, windows.ERROR_FILE_EXISTS:
		return gofs.ErrExist
	case windows.STATUS_NOT_A_DIRECTORY, windows.ERROR_DIRECTORY:
		return gofs.ErrNotDir
	case windows.STATUS_DIRECTORY_NOT_EMPTY, windows.ERROR_DIR_NOT_EMPTY:
		return gofs.ErrNotEmpty
	case windows.STATUS_NAME_TOO_LONG, windows.ERROR_FILENAME_EXCED_RANGE:
		return gofs.ErrNameTooLong
	case windows.STATUS_OBJECT_NAME_INVALID, windows.ERROR_INVALID_NAME:
		return gofs.ErrInvalidName
	case windows.STATUS_NOT_SAME_DEVICE, windows.ERROR_NOT_SAME_DEVICE:
		return gofs.ErrCrossDevice
	}
	return winHandleCode(err)
}

// A query on an already selected handle says nothing about the current
// name. In particular, a failed type query must never authorize creation
// or let ReadDir silently skip a record as a vanished child.
func winHandleCode(err error) error {
	switch err {
	case windows.STATUS_ACCESS_DENIED, windows.STATUS_PRIVILEGE_NOT_HELD, windows.STATUS_MEDIA_WRITE_PROTECTED,
		windows.ERROR_ACCESS_DENIED, windows.ERROR_PRIVILEGE_NOT_HELD, windows.ERROR_WRITE_PROTECT:
		return gofs.ErrPermission
	case windows.STATUS_INVALID_DEVICE_REQUEST, windows.STATUS_NOT_SUPPORTED, windows.STATUS_NOT_IMPLEMENTED,
		windows.ERROR_INVALID_FUNCTION, windows.ERROR_NOT_SUPPORTED, windows.ERROR_CALL_NOT_IMPLEMENTED:
		return gofs.ErrNotSupported
	}
	code, _ := gofs.Classify(err)
	return code
}

// A single-component FILE_CREATE can report the occupied leaf's type
// instead of STATUS_OBJECT_NAME_COLLISION. Only creation has this mapping.
func winCreateFailure(op string, p gofs.Path, err error) error {
	switch err {
	case windows.STATUS_FILE_IS_A_DIRECTORY, windows.STATUS_NOT_A_DIRECTORY:
		return &gofs.OpError{Op: op, Path: p, Code: gofs.ErrExist, Effect: gofs.EffectNone, Err: winCause(err)}
	}
	return winFailure(op, p, err, true)
}

// Keep both the NT status and its Win32 projection available to callers.
func winCause(err error) error {
	if status, ok := err.(windows.NTStatus); ok {
		return errors.Join(status, status.Errno())
	}
	return err
}

func winFailure(op string, p gofs.Path, err error, submitted bool) error {
	if err == nil {
		return nil
	}
	if failure, ok := err.(*gofs.OpError); ok && failure.Op == op && failure.Path == p {
		return failure
	}
	return winOpError(op, p, err, submitted)
}

// Return an independently editable diagnostic for a non-nil failure.
func winOpError(op string, p gofs.Path, err error, submitted bool) *gofs.OpError {
	if failure, ok := err.(*gofs.OpError); ok {
		// A helper may have diagnosed a failed cleanup or binding before
		// the caller's operation and virtual path were known.
		result := *failure
		result.Op, result.Path = op, p
		return &result
	}
	code := winCode(err)
	return &gofs.OpError{Op: op, Path: p, Code: code, Effect: winEffect(err, code, submitted), Err: winCause(err)}
}

func winHandleError(stage string, err error, submitted bool) error {
	if err == nil {
		return nil
	}
	code := winHandleCode(err)
	return &gofs.OpError{Stage: stage, Code: code, Effect: winEffect(err, code, submitted), Err: winCause(err)}
}

func winEffect(err, code error, submitted bool) gofs.Effect {
	if !submitted || code != nil {
		return gofs.EffectNone
	}
	switch err {
	case windows.STATUS_SHARING_VIOLATION, windows.ERROR_SHARING_VIOLATION,
		windows.STATUS_DELETE_PENDING, windows.ERROR_DELETE_PENDING:
		return gofs.EffectNone
	}
	return gofs.EffectUnknown
}

// Keep the caller's operand even when a different component failed, such
// as a destination ancestor in Rename or a child in ReadDir.
func winLookupFailure(op string, path, component gofs.Path, err error) error {
	failure := winOpError(op, path, err, false)
	failure.Component = component
	return failure
}

func winCloseError(op string, p gofs.Path, prior, closeErr error, applied bool) error {
	if closeErr == nil {
		return prior
	}
	effect := gofs.EffectNone
	if prior != nil {
		_, effect = gofs.Classify(prior)
	} else if applied {
		effect = gofs.EffectApplied
	}
	failure := &gofs.OpError{Op: op, Path: p, Stage: "close", Effect: effect, Err: errors.Join(winCause(prior), closeErr)}
	if earlier, ok := prior.(*gofs.OpError); ok {
		failure.Component, failure.NewPath = earlier.Component, earlier.NewPath
	}
	return failure
}

func winLength(h windows.Handle) (int64, error) {
	var stat windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &stat); err != nil {
		return 0, winHandleError("GetFileInformationByHandle", err, false)
	}
	return winSize(stat), nil
}

// The signed length is negative when the native size exceeds MaxInt64.
func winSize(stat windows.ByHandleFileInformation) int64 {
	return int64(stat.FileSizeHigh)<<32 | int64(stat.FileSizeLow)
}

func winResize(h windows.Handle, size int64) error {
	buf := winLargeInteger(size)
	err := windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, &buf[0], uint32(len(buf)), windows.FileEndOfFileInformation)
	return winHandleError("FileEndOfFileInformation", err, true)
}

func (b winBinding) deleteOnClose(h windows.Handle) error {
	if b.legacyUnlinkRename() {
		// FILE_DISPOSITION_INFORMATION contains one NT BOOLEAN.
		deleteFile := byte(1)
		err := windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, &deleteFile, 1, windows.FileDispositionInformation)
		return winDispositionError("FileDispositionInformation", err)
	}
	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS)
	err := windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, (*byte)(unsafe.Pointer(&flags)), 4, windows.FileDispositionInformationEx)
	return winDispositionError("FileDispositionInformationEx", err)
}

// Disposition tests emptiness on the selected object. A missing-name
// status here cannot establish that the caller's path is vacant.
func winDispositionError(stage string, err error) error {
	switch err {
	case windows.STATUS_DIRECTORY_NOT_EMPTY, windows.ERROR_DIR_NOT_EMPTY:
		return &gofs.OpError{Stage: stage, Code: gofs.ErrNotEmpty, Effect: gofs.EffectNone, Err: winCause(err)}
	case windows.STATUS_INVALID_PARAMETER, windows.STATUS_INVALID_INFO_CLASS:
		return &gofs.OpError{Stage: stage, Code: gofs.ErrNotSupported, Effect: gofs.EffectNone, Err: winCause(err)}
	}
	return winHandleError(stage, err, true)
}

// FILE_RENAME_INFORMATION has pointer-sized padding before RootDirectory.
// The trailing name is counted in bytes and starts before the tail padding.
func winRename(h windows.Handle, dest winSlot, replace bool) error {
	wide, err := windows.UTF16FromString(dest.name)
	if err != nil {
		return err
	}
	type renameInfo struct {
		Flags  uint32
		Parent windows.Handle
		Length uint32
		Name   [1]uint16
	}
	n := len(wide) - 1
	buf := winAlignedBuffer(int(unsafe.Sizeof(renameInfo{})) + 2*n)
	info := (*renameInfo)(unsafe.Pointer(&buf[0]))
	info.Parent = dest.h
	info.Length = uint32(2 * n)
	class := uint32(windows.FileRenameInformation)
	stage := "FileRenameInformation"
	if replace {
		info.Flags = windows.FILE_RENAME_REPLACE_IF_EXISTS
		if dest.localNTFS && !dest.legacyUnlinkRename() {
			// Let compatible readers keep the old destination open.
			// The extended class uses the same layout with a flags word
			// in place of the legacy boolean and its padding.
			const fileRenameInformationEx = 65
			class = fileRenameInformationEx
			stage = "FileRenameInformationEx"
			info.Flags |= windows.FILE_RENAME_POSIX_SEMANTICS
		}
	}
	copy(unsafe.Slice(&info.Name[0], n), wide)
	err = windows.NtSetInformationFile(h, &windows.IO_STATUS_BLOCK{}, &buf[0], uint32(len(buf)), class)
	return winRenameError(stage, err)
}

// The source and destination parent are already open. A missing-name
// status at submission cannot establish which name is absent or whether
// a staged link is still safe to discard.
func winRenameError(stage string, err error) error {
	if err == nil {
		return nil
	}
	code := winCode(err)
	switch {
	case code == gofs.ErrNotExist:
		code = nil
	case err == windows.STATUS_INVALID_INFO_CLASS:
		code = gofs.ErrNotSupported
	}
	return &gofs.OpError{Stage: stage, Code: code, Effect: winEffect(err, code, true), Err: winCause(err)}
}

var (
	ntdll                = windows.NewLazySystemDLL("ntdll.dll")
	ntQueryDirectoryFile = ntdll.NewProc("NtQueryDirectoryFile")
	ntWriteFile          = ntdll.NewProc("NtWriteFile")
)

// A single maximum-length UNICODE_STRING plus the 64-byte header fits.
// A provider returning an incomplete record terminates the scan.
func winQueryNative(h windows.Handle, buf []byte) (uintptr, windows.NTStatus) {
	var status windows.IO_STATUS_BLOCK
	r, _, _ := ntQueryDirectoryFile.Call(uintptr(h), 0, 0, 0, uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 1, 0, 0, 0) // FileDirectoryInformation
	return status.Information, windows.NTStatus(r)
}

func winQueryFailure(status windows.NTStatus) error {
	switch status {
	case windows.STATUS_NO_MORE_FILES, windows.STATUS_NO_SUCH_FILE:
		return io.EOF
	case windows.STATUS_BUFFER_OVERFLOW, windows.STATUS_BUFFER_TOO_SMALL:
		return &gofs.OpError{Stage: "NtQueryDirectoryFile", Code: gofs.ErrNameTooLong, Effect: gofs.EffectNone, Err: winCause(status)}
	default:
		// This query enumerates a live handle. Only a child lookup
		// can establish that a particular name has disappeared.
		return winHandleError("NtQueryDirectoryFile", status, false)
	}
}

func winRead(h windows.Handle, p []byte) (uint64, error) {
	var n uint32
	err := windows.ReadFile(h, p, &n, nil)
	if n == 0 && err == windows.ERROR_HANDLE_EOF {
		return 0, nil
	}
	return uint64(n), winHandleError("ReadFile", err, false)
}

func winWrite(h windows.Handle, p []byte, appendMode bool) (uint64, error) {
	if !appendMode {
		var n uint32
		err := windows.WriteFile(h, p, &n, nil)
		return uint64(n), winHandleError("WriteFile", err, true)
	}
	// FILE_WRITE_TO_END_OF_FILE places this write at EOF and advances
	// the synchronous handle's own position, even on a resizable handle.
	offset := winLargeInteger(-1)
	var status windows.IO_STATUS_BLOCK
	r, _, _ := ntWriteFile.Call(uintptr(h), 0, 0, 0, uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&p[0])), uintptr(len(p)), uintptr(unsafe.Pointer(&offset[0])), 0)
	if r != 0 {
		return 0, winHandleError("NtWriteFile", windows.NTStatus(r), true)
	}
	return uint64(status.Information), nil
}

func winWriteFailure(path gofs.Path, err error, transferred int) error {
	failure := winOpError("Write", path, err, true)
	if transferred > 0 && failure.Effect == gofs.EffectNone {
		failure.Effect = gofs.EffectPartial
		if failure.Code == gofs.ErrNotSupported {
			// A capability refusal promises an unchanged file.
			failure.Code = nil
		}
	}
	return failure
}

// FileFsDeviceInformation comes from the bound volume, so a reassigned
// letter cannot change the decision.
func winLocalDisk(h windows.Handle) bool {
	const (
		fileFsDeviceInformation = 4
		fileDeviceDisk          = 7
		fileRemoteDevice        = 0x10
	)
	var status windows.IO_STATUS_BLOCK
	var dev struct{ Type, Characteristics uint32 }
	result, _, _ := ntdll.NewProc("NtQueryVolumeInformationFile").Call(uintptr(h), uintptr(unsafe.Pointer(&status)),
		uintptr(unsafe.Pointer(&dev)), unsafe.Sizeof(dev), fileFsDeviceInformation)
	return result == 0 && dev.Type == fileDeviceDisk && dev.Characteristics&fileRemoteDevice == 0
}
