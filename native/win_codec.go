package native

import (
	"encoding/binary"
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Validate before acquiring any handles. Walk the string directly so
// a long or malformed path never needs a slice of all its components.
// A single final separator leaves an empty suffix after a valid name.
func winHostNames(suffix string) error {
	// @ decreases len(suffix)
	for suffix != "" {
		name, rest, _ := strings.Cut(suffix, `\`)
		// @ goStringLength(name)
		if !fssupport.ValidName(name) {
			return gofs.ErrInvalidPath
		}
		if err := winName(name, 0); err != nil {
			return err
		}
		suffix = rest
	}
	return nil
}

// DOS also reserves device names before extensions and recognizes the
// superscript digits 1, 2 and 3 in COM and LPT names.
func winDevice(name string) bool {
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		switch base[3:] {
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

// Zero limit means that only the NT counted-string limit is known.
func winName(name string, limit uint32) error {
	if name == "" || strings.HasSuffix(name, " ") || strings.HasSuffix(name, ".") ||
		!utf8.ValidString(name) || strings.ContainsAny(name, `/\:<>"|?*`) {
		return gofs.ErrInvalidName
	}
	units := uint32(0)
	// @ invariant 0 <= units && units <= 32766
	// @ decreases len(rest)
	for rest := name; len(rest) > 0; {
		r, width := utf8.DecodeRuneInString(rest)
		rest = rest[width:]
		if r < 32 {
			return gofs.ErrInvalidName
		}
		units++
		if r > 0xffff {
			units++
		}
		if units > 32766 || limit != 0 && units > limit {
			return gofs.ErrNameTooLong
		}
	}
	if winDevice(name) {
		return gofs.ErrInvalidName
	}
	return nil
}

const winDirBufferSize = 65536 + 64

// Reject malformed pairs before decoding. utf16.Decode alone would alias
// them to a genuine U+FFFD in the same directory.
//
// @ preserves acc(data, 1/2)
// @ ensures !ok ==> text == ""
// @ ensures len(text) <= 2 * len(data)
func winText(data []byte) (text string, ok bool) {
	// @ winSuffixes(data)
	if len(data) > winDirBufferSize || len(data)%2 != 0 {
		return "", false
	}
	var out strings.Builder // @ addressable: out
	// @ invariant 0 <= i && i <= len(data) && i % 2 == 0
	// @ invariant acc(&out) && out.remaining == 0 && len(out.text) <= 2 * i
	// @ invariant acc(data, 1/2)
	// @ decreases len(data)-i
	for i := 0; i < len(data); {
		r := rune(binary.LittleEndian.Uint16(data[i:]))
		i += 2
		if utf16.IsSurrogate(r) {
			if len(data)-i < 2 {
				return "", false
			}
			r = utf16.DecodeRune(r, rune(binary.LittleEndian.Uint16(data[i:])))
			if r == utf8.RuneError {
				return "", false
			}
			i += 2
		}
		out.WriteRune(r)
	}
	return out.String(), true
}

// @ requires ErrInvalidName != nil
// @ preserves acc(data, 1/2)
// @ ensures err != nil ==> name == "" && rest == nil
// @ ensures err == nil ==> len(rest) < len(data) && cap(rest) == cap(data) - (len(data)-len(rest))
// @ ensures err == nil ==> forall j int :: { &rest[j] } 0 <= j && j < len(rest) ==> &rest[j] == &data[len(data)-len(rest)+j]
func winDirRecord(data []byte) (name string, rest []byte, err error) {
	// @ winSuffixes(data)
	if len(data) < 64 || len(data) > winDirBufferSize {
		return "", nil, gofs.ErrInvalidName
	}
	// Reject oversized wire values before narrowing them to a 32-bit int.
	next := binary.LittleEndian.Uint32(data)
	length := binary.LittleEndian.Uint32(data[60:])
	if next > uint32(len(data)) || length > uint32(len(data)) {
		return "", nil, gofs.ErrInvalidName
	}
	end, advance, ok := winRecordBounds(len(data), int(next), int(length))
	if !ok {
		return "", nil, gofs.ErrInvalidName
	}
	field := data[64:end]
	// @ assert forall j int :: { &field[j] } 0 <= j && j < len(field) ==> &field[j] == &data[64+j]
	name, ok = winText(field)
	if !ok {
		// A malformed native name cannot be expressed as a virtual
		// component. Keep its bytes without retaining the cursor buffer.
		return "", nil, fmt.Errorf("%w: UTF-16LE %x", gofs.ErrInvalidName, field)
	}
	return name, data[advance:], nil
}

const winReparseMax = 16 * 1024

func winRelative(raw string) bool {
	if len(raw) == 0 {
		return false
	}
	return raw[0] != '/' && utf8.ValidString(raw) && !strings.ContainsAny(raw, "\x00\\:")
}

// REPARSE_DATA_BUFFER for a relative symlink. Store identical substitute
// and print names. No lookup, normalization or dot removal is involved.
//
// @ requires ErrInvalidLink != nil
// @ ensures err != nil ==> data == nil
// @ ensures err == nil ==> acc(data) && 20 <= len(data) && len(data) <= winReparseMax
func winLinkData(raw string) (data []byte, err error) {
	if len(raw) > winReparseMax || !winRelative(raw) {
		return nil, gofs.ErrInvalidLink
	}
	wide := winLinkUnits(strings.ReplaceAll(raw, "/", `\`))
	n := len(wide) * 2
	if 20+2*n > winReparseMax {
		return nil, gofs.ErrInvalidLink
	}
	data = make([]byte, 20+2*n)
	// @ winSuffixes(data)
	le := binary.LittleEndian
	le.PutUint32(data, winLinkTag)
	le.PutUint16(data[4:], uint16(len(data)-8))
	le.PutUint16(data[10:], uint16(n))
	le.PutUint16(data[12:], uint16(n))
	le.PutUint16(data[14:], uint16(n))
	le.PutUint32(data[16:], 1) // SYMLINK_FLAG_RELATIVE
	// @ invariant acc(data) && acc(wide) && 0 <= i && i <= len(wide)
	for i := 0; i < len(wide); i++ {
		le.PutUint16(data[20+2*i:], wide[i])
	}
	// @ ghost var q perm = 1/2
	dst, src := data[20+n:], data[20:20+n]
	// @ assert forall j int :: { &dst[j] } 0 <= j && j < len(dst) ==> &dst[j] == &data[20+n+j]
	// @ assert forall j int :: { &src[j] } 0 <= j && j < len(src) ==> &src[j] == &data[20+j]
	copy(dst, src) // @ with: q
	return data, nil
}

// @ requires ErrNotSupported != nil
// @ preserves acc(data, 1/2)
// @ ensures err != nil ==> target == LinkTarget{}
func winReadLink(data []byte) (target gofs.LinkTarget, err error) {
	// @ winSuffixes(data)
	le := binary.LittleEndian
	if len(data) < 20 || len(data) > winReparseMax || le.Uint32(data) != winLinkTag ||
		int(le.Uint16(data[4:])) != len(data)-8 || le.Uint32(data[16:]) != 1 {
		return gofs.LinkTarget{}, gofs.ErrNotSupported
	}
	buf := data[20:]
	offset := int(le.Uint16(data[8:]))
	end, ok := winField(len(buf), offset, int(le.Uint16(data[10:])))
	printOffset := int(le.Uint16(data[12:]))
	printEnd, printOK := winField(len(buf), printOffset, int(le.Uint16(data[14:])))
	if !ok || !printOK {
		return gofs.LinkTarget{}, gofs.ErrNotSupported
	}
	printName := buf[printOffset:printEnd]
	// @ assert forall j int :: { &printName[j] } 0 <= j && j < len(printName) ==> &printName[j] == &data[20+printOffset+j]
	if _, valid := winText(printName); !valid {
		return gofs.LinkTarget{}, gofs.ErrNotSupported
	}
	substitute := buf[offset:end]
	// @ assert forall j int :: { &substitute[j] } 0 <= j && j < len(substitute) ==> &substitute[j] == &data[20+offset+j]
	s, ok := winText(substitute)
	raw := strings.ReplaceAll(s, `\`, "/")
	if !ok || strings.Contains(s, "/") || !winRelative(raw) {
		return gofs.LinkTarget{}, gofs.ErrNotSupported
	}
	return gofs.NewLinkTarget(raw), nil
}
