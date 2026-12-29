package native

import (
	"io"

	"golang.org/x/sys/windows"
)

// @ requires h != 0 && len(buf) == winDirBufferSize
// @ preserves acc(buf)
// @ ensures err == nil ==> 0 < len(data) && len(data) <= len(buf) && cap(data) == cap(buf)
// @ ensures err == nil ==> forall j int :: { &data[j] } 0 <= j && j < len(data) ==> &data[j] == &buf[j]
func winQueryDir(h windows.Handle, buf []byte) (data []byte, err error) {
	count, status := winQueryNative(h, buf)
	return winDirectoryResult(buf, count, status)
}

// @ requires 0 <= count && len(buf) <= maxPathLen
// @ ensures err == nil ==> 0 < len(data) && uintptr(len(data)) == count && len(data) <= len(buf) && cap(data) == cap(buf)
// @ ensures err == nil ==> forall j int :: { &data[j] } 0 <= j && j < len(data) ==> &data[j] == &buf[j]
// @ ensures err != nil ==> data == nil
func winDirectoryResult(buf []byte, count uintptr, status windows.NTStatus) (data []byte, err error) {
	// @ winQuerySentinels()
	if status != 0 {
		return nil, winQueryFailure(status)
	}
	data, ok := winQueryBytes(buf, uint64(count))
	if !ok {
		return nil, winHandleError("NtQueryDirectoryFile", io.ErrUnexpectedEOF, false)
	}
	return data, nil
}
