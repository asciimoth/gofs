package native

// A native UTF-16 field uses byte offsets. Check by subtraction before
// forming the end, even for malformed records on 32-bit systems.
//
// @ requires 0 <= size && size <= maxPathLen
// @ ensures 0 <= offset && offset <= size && 0 <= length && length <= size-offset && offset % 2 == 0 && length % 2 == 0 ==> ok
// @ ensures ok ==> 0 <= offset && offset <= end && end <= size
// @ ensures ok ==> end == offset + length && offset % 2 == 0 && length % 2 == 0
// @ ensures !ok ==> end == 0
func winField(size, offset, length int) (end int, ok bool) {
	if offset < 0 || offset > size || length < 0 {
		return 0, false
	}
	if length > size-offset {
		return 0, false
	}
	if offset%2 != 0 || length%2 != 0 {
		return 0, false
	}
	return offset + length, true
}

// A FILE_DIRECTORY_INFORMATION record ends at the next aligned record,
// or at the end of the returned bytes for the last entry.
//
// @ requires 0 <= size && size <= maxPathLen
// @ ensures 0 < length && length <= size-64 && length % 2 == 0 && (next == 0 || (64+length <= next && next % 8 == 0 && next <= size-64)) ==> ok
// @ ensures ok ==> 64 < end && end <= advance && advance <= size
// @ ensures ok ==> end == 64 + length && (next == 0 ? advance == size : advance == next)
// @ ensures ok && next != 0 ==> next % 8 == 0 && next <= size-64
// @ ensures ok ==> length % 2 == 0
// @ ensures !ok ==> end == 0 && advance == 0
func winRecordBounds(size, next, length int) (end, advance int, ok bool) {
	end, ok = winField(size, 64, length)
	if !ok || length == 0 {
		return 0, 0, false
	}
	if next == 0 {
		return end, size, true
	}
	if next < end || next%8 != 0 || next > size-64 {
		return 0, 0, false
	}
	return end, next, true
}

// Directory and reparse queries both require a nonempty result. Check
// the unsigned count against the supplied length before slicing.
//
// @ requires 0 <= count && len(buf) <= maxPathLen
// @ ensures ok == (0 < count && count <= uint64(len(buf)))
// @ ensures !ok ==> data == nil
// @ ensures ok ==> uint64(len(data)) == count && cap(data) == cap(buf)
// @ ensures ok ==> forall j int :: { &data[j] } 0 <= j && j < len(data) ==> &data[j] == &buf[j]
func winQueryBytes(buf []byte, count uint64) (data []byte, ok bool) {
	if count == 0 || count > uint64(len(buf)) {
		return nil, false
	}
	return buf[:count], true
}
