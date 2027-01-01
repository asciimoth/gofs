package fsarchive

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/asciimoth/gofs"
)

func (b *builder) indexTar(data []byte) error {
	for {
		if err := b.check(); err != nil {
			return err
		}
		if len(data) < blockSize {
			return malformed("tar header", io.ErrUnexpectedEOF)
		}
		if zeroes(data[:blockSize]) {
			return b.tarEnd(data)
		}
		var controls tarControls
		headers, err := b.tarHeaders(data, &controls)
		if err != nil {
			return memberError(controls.name(), err)
		}
		h, err := tar.NewReader(bytes.NewReader(headers)).Next()
		// Host path rules are irrelevant to the archive namespace.
		if err != nil && err != tar.ErrInsecurePath {
			return memberError(controls.name(), malformed("tar header", unexpected(err)))
		}
		if err := charge(&b.limits.MaxNameBytes, uint64(len(h.Name)), "names"); err != nil {
			return memberError(h.Name, err)
		}
		// archive/tar slices PAX values out of one string for the whole
		// control body. A short name or link returned to a caller could
		// otherwise retain a large comment or xattr after every close.
		if h.PAXRecords["path"] != "" {
			h.Name = strings.Clone(h.Name)
		}
		if h.PAXRecords["linkpath"] != "" {
			h.Linkname = strings.Clone(h.Linkname)
		}
		n, err := b.tarNode(h, headers[len(headers)-blockSize:])
		if err != nil {
			return memberError(h.Name, err)
		}
		body, rest, err := tarBody(data[len(headers):], uint64(h.Size))
		if err != nil {
			return memberError(h.Name, err)
		}
		if n.file != nil {
			n.file.data = body
		}
		if _, err := b.insert(h.Name, n); err != nil {
			return memberError(h.Name, err)
		}
		data = rest
	}
}

func zeroes(p []byte) bool {
	for _, v := range p {
		if v != 0 {
			return false
		}
	}
	return true
}

func (b *builder) tarEnd(data []byte) error {
	if len(data) < 2*blockSize {
		return malformed("tar end", io.ErrUnexpectedEOF)
	}
	if !zeroes(data[blockSize : 2*blockSize]) {
		return malformed("tar end", tar.ErrHeader)
	}
	for data = data[2*blockSize:]; len(data) != 0; {
		if err := b.check(); err != nil {
			return err
		}
		n := min(blockSize, len(data))
		if !zeroes(data[:n]) {
			if len(data) >= blockSize && tarChecksum(data[:blockSize]) {
				return unsupported("concatenated tar")
			}
			return malformed("tar suffix", tar.ErrHeader)
		}
		data = data[n:]
	}
	return nil
}

func tarChecksum(block []byte) bool {
	want, err := strconv.ParseUint(string(bytes.Trim(block[148:156], " \x00")), 8, 32)
	// Older tar producers summed signed bytes. Accept both encodings,
	// just as archive/tar does for the ordinary member header.
	var sum, signed int64
	for i, v := range block {
		if i >= 148 && i < 156 {
			v = ' '
		}
		sum += int64(v)
		signed += int64(int8(v))
	}
	return err == nil && (sum == int64(want) || signed == int64(want))
}

func tarBody(data []byte, size uint64) ([]byte, []byte, error) {
	body, padding, rest, ok := splitTar(data, size)
	if !ok {
		return nil, nil, malformed("tar extent", io.ErrUnexpectedEOF)
	}
	if !zeroes(padding) {
		return nil, nil, malformed("tar padding", tar.ErrHeader)
	}
	return body, rest, nil
}

// Preflight each physical record before archive/tar merges extensions.
// Give Next only the admitted header sequence. This keeps controls in the
// record and metadata budgets and prevents speculative sparse-map reads.
func (b *builder) tarHeaders(data []byte, controls *tarControls) ([]byte, error) {
	rest := data
	for {
		// indexTar already handled the normal end marker. Here a zero
		// block after a control means its member header is missing.
		if len(rest) < blockSize || zeroes(rest[:blockSize]) {
			return nil, malformed("tar header", io.ErrUnexpectedEOF)
		}
		block := rest[:blockSize]
		rest = rest[blockSize:]
		controls.header = block
		if err := charge(&b.limits.MaxRecords, 1, "records"); err != nil {
			return nil, err
		}
		if err := charge(&b.limits.MaxMetadataBytes, blockSize, "metadata"); err != nil {
			return nil, err
		}
		if !validTarNumbers(block) {
			return nil, malformed("tar numeric field", tar.ErrHeader)
		}
		// Check every physical name, including control records and
		// placeholders. Only the effective name goes through canonical.
		if !validTarText(block[:100]) || !validTarText(tarPrefix(block)) {
			return nil, malformed("tar name", tar.ErrHeader)
		}
		if !validTarText(block[157:257]) {
			return nil, malformed("tar link target", tar.ErrHeader)
		}
		kind := block[156]
		switch kind {
		case tar.TypeGNUSparse, tar.TypeXGlobalHeader:
			if !tarChecksum(block) {
				return nil, malformed("tar checksum", tar.ErrHeader)
			}
			return nil, unsupported("sparse or global tar record")
		case tar.TypeXHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			next, err := controls.consume(block, rest, &b.limits)
			if err != nil {
				return nil, err
			}
			if err := b.check(); err != nil {
				return nil, err
			}
			rest = next
			continue
		}
		// archive/tar merges link targets even for non-link types,
		// where the resulting Linkname would be silently discarded.
		path, link := controls.fields["path"], controls.fields["linkpath"]
		isLink := kind == tar.TypeLink || kind == tar.TypeSymlink
		if link != nil && !isLink {
			return nil, malformed("link target on non-link", tar.ErrHeader)
		}
		// Next copies long fields while merging them. Check overrides in
		// the pinned bytes first, then charge the final name once in indexTar.
		if int64(len(path)) > b.limits.MaxNameBytes {
			return nil, limit("names")
		}
		if int64(len(link)) > b.limits.MaxLinkBytes {
			return nil, limit("link bytes")
		}
		return data[:len(data)-len(rest)], nil
	}
}

// A fixed-width name can fill its field or end in NUL padding.
// archive/tar would silently drop any suffix after the first NUL.
func validTarText(field []byte) bool {
	return bytes.IndexByte(bytes.TrimRight(field, "\x00"), 0) < 0
}

func tarPrefix(block []byte) []byte {
	if string(block[257:263]) != "ustar\x00" {
		return nil
	}
	// STAR reserves the end of the ustar prefix for timestamps.
	if string(block[508:]) == "tar\x00" {
		return block[345:476]
	}
	return block[345:500]
}

// archive/tar stops parsing octal fields at the first NUL after a digit.
// Only padding may follow it. GNU binary numbers can contain any byte.
func validTarNumbers(block []byte) bool {
	// A blank checksum must not match a signed byte sum of zero.
	if !hasNumber(block[148:156]) {
		return false
	}
	valid := func(field []byte) bool {
		return field[0]&0x80 != 0 || bytes.IndexByte(bytes.Trim(field, " \x00"), 0) < 0
	}
	for _, field := range [][]byte{
		block[100:108], block[108:116], block[116:124], // mode, uid, gid
		block[124:136], block[136:148], block[148:156], // size, mtime, checksum
	} {
		if !valid(field) {
			return false
		}
	}
	// V7 leaves the device numbers and extended timestamps undefined.
	switch {
	case string(block[257:265]) == "ustar  \x00":
		// archive/tar can reinterpret invalid GNU timestamps as a
		// ustar prefix for compatibility with pre-Go 1.8 writers.
		if !validTarTime(block[345:357]) || !validTarTime(block[357:369]) {
			return false
		}
	case string(block[257:263]) == "ustar\x00":
		if string(block[508:]) == "tar\x00" && (!validTarTime(block[476:488]) || !validTarTime(block[488:500])) {
			return false
		}
	default:
		return true
	}
	return valid(block[329:337]) && valid(block[337:345])
}

func validTarTime(field []byte) bool {
	if field[0]&0x80 == 0 {
		digits := bytes.Trim(field, " \x00")
		if len(digits) == 0 {
			return true
		}
		_, err := strconv.ParseUint(string(digits), 8, 64)
		return err == nil
	}
	// The 95 bits after the marker must sign-extend an int64.
	high := binary.BigEndian.Uint32(field)
	if field[4]&0x80 != 0 {
		return high == math.MaxUint32
	}
	return high == 1<<31
}

// GNU long text and PAX may describe different fields of one member.
// Track their effective keys together so neither can shadow the other.
type tarControls struct {
	header []byte
	pax    bool
	fields map[string][]byte
}

// On a failed merge prefer the effective name over a truncated placeholder.
// Ordinary successful headers already supply the name through archive/tar.
func (c *tarControls) name() string {
	if path := c.fields["path"]; path != nil {
		return string(path)
	}
	name := bytes.TrimRight(c.header[:100], "\x00")
	if prefix := bytes.TrimRight(tarPrefix(c.header), "\x00"); len(prefix) != 0 {
		return string(prefix) + "/" + string(name)
	}
	return string(name)
}

// GNU control records may encode the 12-byte size in base 256. Only
// nonnegative lengths representable by archive/tar's int64 are valid.
func controlSize(field []byte) (uint64, error) {
	if field[0]&0x80 == 0 {
		return strconv.ParseUint(string(bytes.Trim(field, " \x00")), 8, 64)
	}
	size := binary.BigEndian.Uint64(field[4:])
	if binary.BigEndian.Uint32(field) != 1<<31 || size > math.MaxInt64 {
		return 0, tar.ErrHeader
	}
	return size, nil
}

func (c *tarControls) consume(block, rest []byte, l *Limits) ([]byte, error) {
	if !tarChecksum(block) {
		return nil, malformed("tar control checksum", tar.ErrHeader)
	}
	size, err := controlSize(block[124:136])
	if err != nil {
		return nil, malformed("tar control size", err)
	}
	// Match archive/tar's special-file cap before calling Next.
	if size > 1<<20 {
		return nil, limit("tar control")
	}
	if err := charge(&l.MaxMetadataBytes, size, "metadata"); err != nil {
		return nil, err
	}
	body, next, err := tarBody(rest, size)
	if err != nil {
		return nil, err
	}
	if c.fields == nil {
		c.fields = make(map[string][]byte)
	}
	if block[156] == tar.TypeXHeader {
		if c.pax {
			return nil, malformed("conflicting PAX headers", tar.ErrHeader)
		}
		c.pax = true
		return next, checkPAX(body, c.fields)
	}
	key := "path"
	if block[156] == tar.TypeGNULongLink {
		key = "linkpath"
	}
	text := bytes.TrimSuffix(body, []byte{0})
	if c.fields[key] != nil || len(text) == 0 || bytes.IndexByte(text, 0) >= 0 {
		return nil, malformed("GNU extension", tar.ErrHeader)
	}
	c.fields[key] = text
	return next, nil
}

// archive/tar otherwise silently overwrites duplicate keys and can
// interpret sparse layout before handing the effective header to us.
func checkPAX(records []byte, fields map[string][]byte) error {
	for len(records) != 0 {
		length, _, ok := bytes.Cut(records, []byte(" "))
		// Record lengths and payload sizes are unsigned decimal fields.
		// archive/tar's signed conversions would accept a leading sign.
		n, err := strconv.ParseUint(string(length), 10, 64)
		if !ok || err != nil || n <= uint64(len(length)+2) || n > uint64(len(records)) || records[n-1] != '\n' {
			return malformed("PAX length", tar.ErrHeader)
		}
		rawKey, value, ok := bytes.Cut(records[len(length)+1:n-1], []byte("="))
		key := string(rawKey)
		if !ok || key == "" || strings.IndexByte(key, 0) >= 0 || fields[key] != nil {
			return malformed("PAX key", tar.ErrHeader)
		}
		fields[key] = value
		switch key {
		case "path", "linkpath":
			if len(value) == 0 || bytes.IndexByte(value, 0) >= 0 {
				return malformed("PAX value", tar.ErrHeader)
			}
		case "size":
			if _, err := strconv.ParseUint(string(value), 10, 63); err != nil {
				return malformed("PAX size", tar.ErrHeader)
			}
		case "uid", "gid", "mtime", "atime", "ctime", "uname", "gname", "comment", "charset":
			// archive/tar validates standard numeric and time fields.
		case "hdrcharset":
			if string(value) != "BINARY" && string(value) != "ISO-IR 10646 2000 UTF-8" {
				return unsupported("PAX header character set")
			}
		default:
			if !strings.HasPrefix(key, "SCHILY.xattr.") && !strings.HasPrefix(key, "LIBARCHIVE.xattr.") {
				return unsupported("PAX " + strconv.Quote(key))
			}
		}
		records = records[n:]
	}
	return nil
}

// Compare Unix seconds before using calendar fields. Extreme int64 times
// can wrap inside time.Time, and Year returns a host-sized int. Keep the
// same representable UTC calendar range on 32-bit and 64-bit hosts.
var (
	firstTarSecond = time.Date(math.MinInt32, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	lastTarSecond  = time.Date(math.MaxInt32, 12, 31, 23, 59, 59, 0, time.UTC).Unix()
)

func (b *builder) tarNode(h *tar.Header, raw []byte) (memberData, error) {
	var n memberData
	switch h.Typeflag {
	case tar.TypeReg:
		n.info.Kind = gofs.KindFile
		n.info.Size, n.info.SizeKnown = h.Size, true
		n.file = &payload{size: h.Size}
	case tar.TypeDir:
		n.info.Kind = gofs.KindDirectory
	case tar.TypeSymlink, tar.TypeLink:
		if int64(len(h.Linkname)) > b.limits.MaxLinkBytes {
			return n, limit("link bytes")
		}
		n.info.Kind, n.target = gofs.KindSymlink, h.Linkname
		if h.Typeflag == tar.TypeLink {
			n.info.Kind = gofs.KindFile
		}
	case tar.TypeFifo, tar.TypeBlock, tar.TypeChar:
		n.info.Kind = gofs.KindOther
	default:
		return n, unsupported("tar member type")
	}
	if n.file == nil && h.Size != 0 {
		return n, malformed("non-file tar payload", tar.ErrHeader)
	}
	if err := b.payload(uint64(h.Size), n.info.Kind); err != nil {
		return n, err
	}
	// Some producers duplicate Unix type bits in Mode. Only Typeflag
	// determines the kind, including the type reported through Info.Mode.
	if hasNumber(raw[100:108]) {
		h.Mode &= 07777
		n.info.Mode, n.info.ModeKnown = h.FileInfo().Mode(), true
	}
	sec := h.ModTime.Unix()
	if firstTarSecond <= sec && sec <= lastTarSecond && (hasNumber(raw[136:148]) || h.PAXRecords["mtime"] != "") {
		n.info.ModTime, n.info.ModTimeKnown = h.ModTime.UTC(), true
	}
	n.info.Owner = b.tarPrincipal("uid", h.Uid, raw[108:116], h.PAXRecords)
	n.info.Group = b.tarPrincipal("gid", h.Gid, raw[116:124], h.PAXRecords)
	return n, nil
}

// Blank fields differ from explicit octal or binary zero.
func hasNumber(field []byte) bool { return len(bytes.Trim(field, " \x00")) != 0 }

// archive/tar validates IDs as int64 but narrows them to int. Octal IDs
// fit on both widths. Recover wider PAX and GNU values from the original
// fields so the same image gives the same principal on 386 and amd64.
func (b *builder) tarPrincipal(key string, parsed int, raw []byte, pax map[string]string) gofs.OptionalPrincipal {
	id := int64(parsed)
	if text := pax[key]; text != "" {
		id, _ = strconv.ParseInt(text, 10, 64)
	} else if raw[0]&0x80 != 0 {
		// Drop the base-256 marker and sign-extend the remaining 63 bits.
		id = int64(binary.BigEndian.Uint64(raw)<<1) >> 1
	} else if !hasNumber(raw) {
		return gofs.OptionalPrincipal{}
	}
	return gofs.WithPrincipal(gofs.PrincipalID{
		Authority: b.pool.domain, Scheme: "unix-" + key, ID: strconv.FormatInt(id, 10),
	})
}
