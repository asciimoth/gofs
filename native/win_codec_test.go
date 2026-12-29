package native

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

func TestWindowsAlignedBuffer(t *testing.T) {
	check := func(buf []byte, size int) {
		t.Helper()
		if len(buf) != size || cap(buf) != size || uintptr(unsafe.Pointer(&buf[0]))%8 != 0 {
			t.Fatalf("requested %d bytes, got length %d, capacity %d, address %p", size, len(buf), cap(buf), buf)
		}
	}
	// Exercise all eight starting addresses even when the allocator
	// already aligns every allocation. Leave extra capacity after the slice.
	var storage [24 + 16]byte
	for offset := 0; offset < 8; offset++ {
		check(winAlign(storage[offset:offset+24+7]), 24)
	}
	for _, size := range []int{18, 26, 32, 34, 534, winDirBufferSize} {
		check(winAlignedBuffer(size), size)
	}
}

func TestWindowsLargeInteger(t *testing.T) {
	for _, value := range []int64{-1, 0, 1<<32 + 3, math.MaxInt64} {
		buf := winLargeInteger(value)
		if len(buf) != 8 || uintptr(unsafe.Pointer(&buf[0]))%8 != 0 || int64(binary.LittleEndian.Uint64(buf)) != value {
			t.Fatalf("LARGE_INTEGER(%d) = %x at %p", value, buf, buf)
		}
	}
}

func TestWindowsHostRoot(t *testing.T) {
	for _, tc := range []struct {
		root   string
		drive  byte
		suffix string
		want   error
	}{
		{`C:\`, 'C', "", nil}, {`d:\test\data\`, 'D', `test\data\`, nil},
		{`A:\`, 'A', "", nil}, {`a:\`, 'A', "", nil}, {`Z:\`, 'Z', "", nil}, {`z:\`, 'Z', "", nil},
		{`[:\`, 0, "", gofs.ErrInvalidPath}, {`C:`, 0, "", gofs.ErrInvalidPath}, {`C:/`, 0, "", gofs.ErrInvalidPath},
		{`C:|`, 0, "", gofs.ErrInvalidPath}, {`C;\`, 0, "", gofs.ErrInvalidPath}, {`C/\`, 0, "", gofs.ErrInvalidPath},
		{`\`, 0, "", gofs.ErrInvalidPath}, {`\x`, 0, "", gofs.ErrInvalidPath}, {`x\`, 0, "", gofs.ErrInvalidPath}, {`\\`, 0, "", gofs.ErrNotSupported},
		{`\\?\`, 0, "", gofs.ErrInvalidPath}, {`\\.x`, 0, "", gofs.ErrNotSupported},
		{`\\?/x`, 0, "", gofs.ErrNotSupported}, {`\\1\`, 0, "", gofs.ErrNotSupported},
		{`\\!\`, 0, "", gofs.ErrNotSupported}, {`\\x\`, 0, "", gofs.ErrNotSupported},
		{`\\x`, 0, "", gofs.ErrNotSupported}, {`/\`, 0, "", gofs.ErrInvalidPath}, {`\/`, 0, "", gofs.ErrInvalidPath},
		{`\\server\share`, 0, "", gofs.ErrNotSupported}, {`\\?\C:\foo`, 0, "", gofs.ErrInvalidPath},
		{`\\.\NUL`, 0, "", gofs.ErrInvalidPath}, {`C:relative`, 0, "", gofs.ErrInvalidPath},
		{`C:\\`, 0, "", gofs.ErrInvalidPath}, {`C:\a\\`, 0, "", gofs.ErrInvalidPath}, {`C:\a\\b`, 0, "", gofs.ErrInvalidPath},
		{`1:\`, 0, "", gofs.ErrInvalidPath}, {`c:\.`, 0, "", gofs.ErrInvalidPath},
		{`c:\..`, 0, "", gofs.ErrInvalidPath}, {`C:\NUL`, 0, "", gofs.ErrInvalidName},
		{`c:\a/b`, 0, "", gofs.ErrInvalidPath}, {"", 0, "", gofs.ErrInvalidPath},
	} {
		letter, suffix, err := winHostRoot(tc.root)
		if letter != tc.drive || suffix != tc.suffix || err != tc.want {
			t.Errorf("%q: got %q %q %v", tc.root, letter, suffix, err)
		}
	}
}

func TestWindowsRecordBounds(t *testing.T) {
	for _, bad := range [][3]int{{0, 0, 0}, {65, 0, 1}, {66, 0, 0}, {66, 72, 2}, {140, 68, 2}, {140, 64, 2}, {140, -1, 2}, {135, 72, 2}, {140, 0, -1}, {140, 0, math.MaxInt}} {
		if _, _, ok := winRecordBounds(bad[0], bad[1], bad[2]); ok {
			t.Errorf("accepted %v", bad)
		}
	}
	for _, tc := range [][3]int{{0, -1, 0}, {8, 9, 0}, {8, 2, -1}, {8, 2, 8}, {8, 1, 2}, {8, 0, 1}} {
		if _, ok := winField(tc[0], tc[1], tc[2]); ok {
			t.Errorf("accepted field %v", tc)
		}
	}
	for _, tc := range []struct {
		dir, rp bool
		tag     uint32
		want    gofs.Kind
	}{{false, false, 0, gofs.KindFile}, {true, false, 0, gofs.KindDirectory}, {true, true, 0xa0000003, gofs.KindSymlink},
		{false, true, 0xa000000c, gofs.KindSymlink}, {true, true, 0x9000001a, gofs.KindOther}} {
		if got := winKind(tc.dir, tc.rp, tc.tag); got != tc.want {
			t.Errorf("kind %d for %+v", got, tc)
		}
	}
}

func TestWindowsNames(t *testing.T) {
	for _, s := range []string{"", "/", "..", "aux", "NUL.txt", "Prn .log", "CONOUT$", "conin$.txt", "cOm¹.log", "lpt²", "COM³", "LPT9", "a\\b", "x:$DATA", "x?", "a\x00b", "a\x1f", "a.", "a ", "\xff"} {
		if err := winName(s, 255); err != gofs.ErrInvalidName {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"abc", "NULx", "COM0", "LPT10", "😀�", "e\u0301", "COM", "..x"} {
		if err := winName(s, 255); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	if winName("😀", 1) != gofs.ErrNameTooLong || winName("😀", 2) != nil ||
		winName(" \uffff", 2) != nil || winName("\U00010000", 1) != gofs.ErrNameTooLong ||
		winName(strings.Repeat("a", 32766), 0) != nil || winName(strings.Repeat("a", 32767), 0) != gofs.ErrNameTooLong {
		t.Fatal("incorrect UTF-16 limit")
	}
	for _, s := range []string{"", "/a", "C:foo", "a\\b", "\xff", "a\x00b", strings.Repeat("a", 4100)} {
		if _, err := winLinkData(s); err != gofs.ErrInvalidLink {
			t.Errorf("link %q: %v", s, err)
		}
	}
}

func TestWindowsLinkData(t *testing.T) {
	// The header takes 20 bytes. Both counted names must fit, including
	// the two UTF-16 units used by the final non-BMP character.
	raw := strings.Repeat("a", (16384-20)/4-2) + "😀"
	data, err := winLinkData(raw)
	if err != nil || len(data) != 16384 {
		t.Fatalf("maximum target: %d bytes, %v", len(data), err)
	}
	if target, err := winReadLink(data); err != nil || target.String() != raw {
		t.Fatalf("maximum target decoded to %d bytes, %v", len(target.String()), err)
	}
	if data, err := winLinkData(raw + "a"); err != gofs.ErrInvalidLink || data != nil {
		t.Fatalf("oversized target: %d bytes, %v", len(data), err)
	}

	// Native producers can put the print name first. Only the substitute
	// field supplies the target, even when the two spellings differ.
	data, err = winLinkData("../target/")
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	n := int(le.Uint16(data[10:]))
	if n != 2*len("../target/") || !bytes.Equal(data[20:20+n], data[20+n:]) {
		t.Fatal("print and substitute names differ")
	}
	le.PutUint16(data[8:], le.Uint16(data[12:]))
	le.PutUint16(data[12:], 0)
	le.PutUint16(data[14:], 2)
	le.PutUint16(data[20:], 'x')
	if target, err := winReadLink(data); err != nil || target.String() != "../target/" {
		t.Fatalf("substitute name: %q, %v", target, err)
	}
	for _, tc := range []struct {
		field int
		value uint16
	}{
		{0, 0}, {0, 0xffff}, {4, 0}, {4, 0xffff}, {8, 1}, {10, 0}, {10, 0xfffe}, {12, 1}, {14, 0xfffe},
		{16, 0}, {16, 3}, {20, 0xd800},
	} {
		bad := append([]byte(nil), data...)
		le.PutUint16(bad[tc.field:], tc.value)
		if target, err := winReadLink(bad); err != gofs.ErrNotSupported || target != (gofs.LinkTarget{}) {
			t.Errorf("field %d set to %#x: %q, %v", tc.field, tc.value, target, err)
		}
	}
	// A slash inside a native substitute name is not a backslash.
	le.PutUint16(data[20+n+2:], '/')
	if _, err := winReadLink(data); err != gofs.ErrNotSupported {
		t.Errorf("accepted mixed native separators: %v", err)
	}
}

func FuzzWindowsNames(f *testing.F) {
	for _, s := range []string{"diskA", "diskZ", "DiskA", "disk@", "eiskA"} {
		f.Add(s, uint16(5))
	}
	f.Add(`\\?\C:\`, uint16(255))
	for _, s := range []string{`4:\`, `C:\..`, `C:\NUL`, strings.Repeat("a", 4100), "diskC", "diskD", "diskc", "disk9", "diskC-old", "disk[", "a\x00", "COM1", "C:\\dir\\", "c:\\", "\\\\server", "�", "😀", "a/b", "..", "\xff", ""} {
		f.Add(s, uint16(12))
	}
	f.Fuzz(func(t *testing.T, s string, limit uint16) {
		letter := winDriveLetter(s)
		match := len(s) == 5 && strings.HasPrefix(s, "disk") && s[4] >= 'A' && s[4] <= 'Z'
		if (letter != 0) != match || letter != 0 && letter != s[4] {
			t.Fatalf("drive %q for %q", letter, s)
		}
		if drive, suffix, err := winHostRoot(s); err == nil {
			if drive < 'A' || drive > 'Z' || len(s) < 3 || suffix != s[3:] || s[1:3] != `:\` {
				t.Fatalf("host root %q", s)
			}
			if suffix != "" {
				for _, name := range strings.Split(strings.TrimSuffix(suffix, `\`), `\`) {
					if !fssupport.ValidName(name) || winName(name, 0) != nil {
						t.Fatalf("host component %q", name)
					}
				}
			}
		}
		if winName(s, uint32(limit)) == nil {
			wide := utf16.Encode([]rune(s))
			if !fssupport.ValidName(s) || !utf8.ValidString(s) || strings.ContainsAny(s, `\:<>"|?*`) || limit != 0 && len(wide) > int(limit) {
				t.Fatalf("accepted %q with limit %d", s, limit)
			}
		}
		data, err := winLinkData(s)
		valid := s != "" && !strings.HasPrefix(s, "/") && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\\:")
		fits := len(s) <= winReparseMax && len(utf16.Encode([]rune(s))) <= (winReparseMax-20)/4
		if (err == nil) != (valid && fits) {
			t.Fatalf("link %q: %v", s, err)
		}
		if err == nil {
			target, err := winReadLink(data)
			if err != nil || target.String() != s {
				t.Fatalf("round-trip %q: %q %v", s, target, err)
			}
		}
	})
}

func winTestRecord(s string, next int) []byte {
	wide := utf16.Encode([]rune(s))
	data := make([]byte, max(next, 64+2*len(wide)))
	binary.LittleEndian.PutUint32(data, uint32(next))
	binary.LittleEndian.PutUint32(data[60:], uint32(2*len(wide)))
	for i, u := range wide {
		binary.LittleEndian.PutUint16(data[64+2*i:], u)
	}
	return data
}

func FuzzWindowsRecords(f *testing.F) {
	data, _ := winLinkData("../😀/�/")
	f.Add(data)
	absolute := append([]byte(nil), data...)
	absolute[20] = '/'
	f.Add(absolute)
	badPrint := append([]byte(nil), data...)
	binary.LittleEndian.PutUint16(badPrint[len(badPrint)-2:], 0xd800)
	f.Add(badPrint)
	if _, err := winReadLink(badPrint); err != gofs.ErrNotSupported {
		f.Fatal("unpaired print name surrogate accepted")
	}
	for _, i := range []int{0, 4, 8, 10, 12, 14, 16, 20} {
		bad := append([]byte(nil), data...)
		bad[i] = 0xff
		f.Add(bad)
	}
	f.Add(append(winTestRecord("a", 72), winTestRecord("😀�", 0)...))
	f.Add(winTestRecord("name", 0))
	f.Add(make([]byte, 63))
	f.Add([]byte{0, 0xd8, 0, 0xdc, 'a', 0})
	for _, bad := range [][]byte{{}, {0}, {0, 0xd8}, {0, 0xdc, 0, 0}, {0, 0xd8, 0, 0xdc}} {
		f.Add(bad)
		rec := winTestRecord("x", 0)
		f.Add(append(rec[:64], bad...))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if s, ok := winText(data); !ok {
			if s != "" {
				t.Fatalf("partial text on decode failure: %q", s)
			}
		} else {
			wide := utf16.Encode([]rune(s))
			if len(wide)*2 != len(data) {
				t.Fatal("UTF-16 length changed")
			}
			for i, u := range wide {
				if u != binary.LittleEndian.Uint16(data[2*i:]) {
					t.Fatal("lossy conversion")
				}
			}
		}
		if target, err := winReadLink(data); err == nil && !winRelative(target.String()) {
			t.Fatalf("decoded %q", target)
		}
		for len(data) > 0 {
			s, rest, err := winDirRecord(data)
			if err != nil {
				if s != "" || rest != nil || !errors.Is(err, gofs.ErrInvalidName) {
					t.Fatalf("invalid record returned %q, %d bytes, %v", s, len(rest), err)
				}
				break
			}
			if len(rest) >= len(data) || s == "" || !utf8.ValidString(s) {
				t.Fatal("malformed record accepted")
			}
			data = rest
		}
	})
}

func TestWindowsDirectoryRecords(t *testing.T) {
	last := winTestRecord("😀�", 0)
	name, rest, err := winDirRecord(append(winTestRecord("a", 72), last...))
	if err != nil || name != "a" || !bytes.Equal(rest, last) {
		t.Fatalf("first record: %q, %x, %v", name, rest, err)
	}
	name, rest, err = winDirRecord(rest)
	if err != nil || name != "😀�" || len(rest) != 0 {
		t.Fatalf("last record: %q, %x, %v", name, rest, err)
	}
	binary.LittleEndian.PutUint16(last[64:], 0xdc00)
	if _, _, err := winDirRecord(last); !errors.Is(err, gofs.ErrInvalidName) || !strings.HasSuffix(err.Error(), " 00dc00defdff") {
		t.Fatalf("lost malformed name: %v", err)
	}
}

func TestWindowsQueryBytes(t *testing.T) {
	buf := make([]byte, 3, 64)
	for _, count := range []uint64{0, 1, 3, 4, 64, 1 << 32, math.MaxUint64} {
		data, ok := winQueryBytes(buf, count)
		if count == 0 || count > uint64(len(buf)) {
			if ok || data != nil {
				t.Fatalf("accepted count %d for a %d-byte query", count, len(buf))
			}
		} else if !ok || uint64(len(data)) != count || &data[0] != &buf[0] || cap(data) != cap(buf) {
			t.Fatalf("lost buffer prefix for count %d", count)
		}
	}
}

func TestWindowsRecordLengths(t *testing.T) {
	// Spare capacity must never stand in for bytes the OS actually returned.
	record := winTestRecord("x", 0)
	for _, offset := range []int{0, 60} {
		for _, value := range []uint32{1 << 31, math.MaxUint32} {
			bad := bytes.Clone(record)
			binary.LittleEndian.PutUint32(bad[offset:], value)
			if name, rest, err := winDirRecord(bad); name != "" || rest != nil || err != gofs.ErrInvalidName {
				t.Fatalf("field %d = %d returned %q, %d bytes, %v", offset, value, name, len(rest), err)
			}
		}
	}
	for n := 0; n < len(record); n++ {
		if _, _, err := winDirRecord(record[:n]); err != gofs.ErrInvalidName {
			t.Fatalf("directory record truncated to %d bytes returned %v", n, err)
		}
	}
	link, err := winLinkData("😀")
	if err != nil {
		t.Fatal(err)
	}
	for n := 0; n < len(link); n++ {
		if target, err := winReadLink(link[:n]); target != (gofs.LinkTarget{}) || err != gofs.ErrNotSupported {
			t.Fatalf("link truncated to %d bytes returned %q, %v", n, target, err)
		}
	}
}

func FuzzWindowsFields(f *testing.F) {
	f.Add(72, 8, uint32(winLinkTag))
	f.Add(0, 2, uint32(winMountTag))
	// Exercise empty fields at the end, negative aligned values and a
	// next record with exactly enough room for its header.
	f.Add(256, 0, uint32(0))
	f.Add(2, -2, uint32(0))
	f.Add(192, 128, uint32(0))
	for _, v := range []int{-2, -1, 0, 1, 2, 64, 66, 72, 81, 192, math.MaxInt} {
		f.Add(v, 2, uint32(v))
	}
	f.Fuzz(func(t *testing.T, offset, length int, tag uint32) {
		const size = 256
		end, ok := winField(size, offset, length)
		validField := offset >= 0 && offset <= size && length >= 0 && length <= size-offset && (offset|length)&1 == 0
		if ok != validField || ok && end != offset+length || !ok && end != 0 {
			t.Fatalf("field (%d,%d) = %d,%v", offset, length, end, ok)
		}
		end, next, ok := winRecordBounds(size, offset, length)
		validLength := length > 0 && length <= size-64 && length%2 == 0
		want := validLength && (offset == 0 || offset >= 64+length && offset%8 == 0 && offset <= size-64)
		wantNext := offset
		if offset == 0 {
			wantNext = size
		}
		if ok != want || ok && (end != 64+length || next != wantNext) || !ok && (end != 0 || next != 0) {
			t.Fatalf("record (%d,%d) = %d,%d,%v", offset, length, end, next, ok)
		}
		wantKind := gofs.KindOther
		if tag == winLinkTag || tag == winMountTag {
			wantKind = gofs.KindSymlink
		}
		if kind := winKind(length%2 == 0, true, tag); kind != wantKind {
			t.Fatalf("tag %#x admitted as %d", tag, kind)
		}
	})
}
