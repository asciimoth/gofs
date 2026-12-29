package native

import (
	"encoding/binary"
	"unsafe"
)

// Windows aligns FILE_ID_INFO, FILE_DIRECTORY_INFORMATION and LARGE_INTEGER
// on 8-byte boundaries. Go only guarantees 4 for uint64 on 386, and a byte
// array can start at an odd stack address in race builds.
const winAlignMask = 8 - 1

func winAlignedBuffer(size int) []byte {
	return winAlign(make([]byte, size+winAlignMask))
}

// Drop the seven bytes of slack from the length and capacity. The cursor
// uses capacity to locate unread records, and native calls use length.
func winAlign(buf []byte) []byte {
	start := int(-uintptr(unsafe.Pointer(&buf[0])) & winAlignMask)
	end := start + len(buf) - winAlignMask
	return buf[start:end:end]
}

func winLargeInteger(value int64) []byte {
	var storage [8 + winAlignMask]byte
	buf := winAlign(storage[:])
	binary.LittleEndian.PutUint64(buf, uint64(value))
	return buf
}
