package fsarchive

import (
	"archive/zip"
	"io"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

type zipEntry struct {
	zipFields
	name          string
	flags, method uint16
	crc           uint32
	info          gofs.Info
	data          []byte
	end           int
}

// Keep only the range and any pending payload check after indexing a
// central record. Sorting these small records leaves node addresses stable.
type zipRange struct {
	start, end int
	name       string
	node       *node
	payload    *payload
}

// Validate the namespace and disjoint extents before opening any decoder.
// In particular, overlapping records cannot multiply decoding work.
func (b *builder) indexZIP(data []byte) error {
	d, err := b.centralDirectory(data)
	if err != nil {
		return err
	}
	// The directory bounds also imply count <= size/46 <= MaxInt.
	local, central := data[:d.start], data[d.start:d.start+d.size]
	ranges, ok := fssupport.AllocateSlice[zipRange](int(d.count))
	if !ok {
		return limit("ZIP index")
	}
	for i := range ranges {
		if err := b.check(); err != nil {
			return err
		}
		var entry zipEntry
		central, err = entry.central(central, &b.limits)
		if err != nil {
			return err
		}
		if err := b.payload(entry.size, entry.info.Kind); err != nil {
			return memberError(entry.name, err)
		}
		if err := entry.local(local, d.zip64, &b.limits); err != nil {
			return memberError(entry.name, err)
		}
		ranges[i], err = b.addZIP(&entry)
		if err != nil {
			return memberError(entry.name, err)
		}
	}
	if len(central) != 0 {
		return badZIP("central count")
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].start < ranges[j].start })
	for i := 1; i < len(ranges); i++ {
		if ranges[i].start < ranges[i-1].end {
			return memberError(ranges[i].name, badZIP("overlapping ZIP entries"))
		}
	}
	// No file can open until capture finishes. Verify non-file records
	// serially, within even a one-decoder budget.
	var verifier zipVerifier
	for _, r := range ranges {
		if r.node.info.IsRegular() {
			continue
		}
		r.node.target, err = verifier.read(b, r.payload)
		if err != nil {
			return memberError(r.name, err)
		}
	}
	return nil
}

// central consumes a single fixed and variable length directory record.
func (e *zipEntry) central(h []byte, l *Limits) ([]byte, error) {
	if len(h) < 46 || le.Uint32(h) != centralSignature {
		return nil, badZIP("central header")
	}
	nameEnd := 46 + int(le.Uint16(h[28:]))
	extraEnd := nameEnd + int(le.Uint16(h[30:]))
	end := extraEnd + int(le.Uint16(h[32:]))
	if nameEnd > len(h) {
		return nil, badZIP("central lengths")
	}
	// The bounded central name also identifies a rejected member in the
	// diagnostic. Only admitted names enter the index.
	err := charge(&l.MaxNameBytes, uint64(nameEnd-46), "names")
	e.name = string(h[46:nameEnd])
	if err != nil {
		return nil, memberError(e.name, err)
	}
	if end > len(h) {
		return nil, memberError(e.name, badZIP("central lengths"))
	}
	if err := e.centralFields(h, h[nameEnd:extraEnd], h[extraEnd:end]); err != nil {
		return nil, memberError(e.name, err)
	}
	return h[end:], nil
}

func (e *zipEntry) centralFields(h, extra, comment []byte) error {
	e.flags, e.method = le.Uint16(h[8:]), le.Uint16(h[10:])
	if e.flags & ^uint16(utf8Flag|descriptorFlag|6) != 0 {
		return unsupported("ZIP flags or encryption")
	}
	if e.flags&utf8Flag != 0 && !utf8.ValidString(e.name) {
		return badZIP("UTF-8 name")
	}
	if e.flags&utf8Flag != 0 && !utf8.Valid(comment) {
		return badZIP("UTF-8 member comment")
	}
	if e.method != zip.Store && e.method != zip.Deflate {
		return unsupported("ZIP method")
	}
	e.crc = le.Uint32(h[16:])
	e.compressed, e.size = uint64(le.Uint32(h[20:])), uint64(le.Uint32(h[24:]))
	e.offset, e.disk = uint64(le.Uint32(h[42:])), uint64(le.Uint16(h[34:]))
	if err := e.extras(extra, le.Uint16(h[14:])); err != nil {
		return err
	}
	if e.method == zip.Store && e.compressed != e.size {
		return badZIP("stored size")
	}
	return e.metadata(le.Uint16(h[4:]), le.Uint32(h[38:]))
}

func (e *zipEntry) metadata(creator uint16, attrs uint32) error {
	dir := strings.HasSuffix(e.name, "/")
	e.info.Kind = gofs.KindFile
	if dir {
		e.info.Kind = gofs.KindDirectory
	}
	switch creator >> 8 {
	case 3, 19: // Unix, macOS.
		mode := attrs >> 16
		switch mode & 0170000 {
		case 0: // No type bits. Retain the marker inference.
		case 0100000:
			e.info.Kind = gofs.KindFile
		case 0040000:
			e.info.Kind = gofs.KindDirectory
		case 0120000:
			e.info.Kind = gofs.KindSymlink
		case 0010000, 0020000, 0060000:
			e.info.Kind = gofs.KindOther
		default:
			return unsupported("ZIP file type")
		}
		if mode&0170000 != 0 {
			h := zip.FileHeader{CreatorVersion: creator, ExternalAttrs: attrs}
			e.info.Mode, e.info.ModeKnown = h.Mode(), true
		}
	case 0, 10, 14:
		if attrs&0x10 != 0 {
			e.info.Kind = gofs.KindDirectory
		}
	}
	if dir != e.info.IsDir() {
		return badZIP("directory marker")
	}
	if !e.info.IsRegular() && !e.info.IsSymlink() && e.size != 0 {
		return badZIP("non-file ZIP payload")
	}
	return nil
}

func (e *zipEntry) local(data []byte, zip64 bool, l *Limits) error {
	start, ok := extent(len(data), e.offset, 30)
	if !ok {
		return badZIP("local offset")
	}
	h := data[e.offset:start]
	if le.Uint32(h) != localSignature || e.flags != le.Uint16(h[6:]) || e.method != le.Uint16(h[8:]) {
		return badZIP("local header")
	}
	names, extras := int(le.Uint16(h[26:])), int(le.Uint16(h[28:]))
	if names+extras > len(data)-start || string(data[start:start+names]) != e.name {
		return badZIP("local name")
	}
	if err := charge(&l.MaxMetadataBytes, uint64(30+names+extras), "metadata"); err != nil {
		return err
	}
	z := zipFields{size: uint64(le.Uint32(h[22:])), compressed: uint64(le.Uint32(h[18:]))}
	// A local ZIP64 header replaces both sizes together. Only the
	// central directory can use a single 64-bit size field.
	if (z.size == math.MaxUint32) != (z.compressed == math.MaxUint32) {
		return badZIP("local ZIP64 sizes")
	}
	if err := z.extras(data[start+names:start+names+extras], le.Uint16(h[12:])); err != nil {
		return err
	}
	// Prefer an NTFS timestamp over a seconds-only timestamp. At equal
	// precision use the central directory, falling back to local metadata.
	if e.modified.IsZero() || z.ntfs && !e.ntfs {
		e.modified = z.modified
	}
	e.info.ModTime, e.info.ModTimeKnown = e.modified, !e.modified.IsZero()
	start += names + extras
	end, ok := extent(len(data), uint64(start), e.compressed)
	if !ok {
		return badZIP("compressed extent")
	}
	e.data = data[start:end:end]
	crc := le.Uint32(h[14:])
	if e.flags&descriptorFlag == 0 {
		if z.size != e.size || z.compressed != e.compressed || crc != e.crc {
			return badZIP("local sizes or CRC")
		}
	} else {
		if z.size != 0 && z.size != e.size || z.compressed != 0 && z.compressed != e.compressed || crc != 0 && crc != e.crc {
			return badZIP("descriptor placeholders")
		}
		// A forced ZIP64 writer can leave both local sizes zero and
		// omit the ZIP64 extra. Use the local version and directory
		// together. A narrow descriptor would also match the prefix
		// of a wide one for an empty member.
		forced := zip64 && le.Uint16(h[4:]) == 45 && z.size == 0 && z.compressed == 0
		n := e.descriptor(data[end:], z.wide || e.wide || forced)
		if n == 0 {
			return badZIP("data descriptor")
		}
		if err := charge(&l.MaxMetadataBytes, uint64(n), "metadata"); err != nil {
			return err
		}
		end += n
	}
	e.end = end
	return nil
}

// The optional signature can also be a legitimate CRC. Try both parses
// and require exactly one match at the width selected by the headers.
func (e *zipEntry) descriptor(data []byte, wide bool) int {
	size := 12
	if wide {
		size = 20
	}
	match := func(p []byte) bool {
		if len(p) < size || le.Uint32(p) != e.crc {
			return false
		}
		if wide {
			return le.Uint64(p[4:]) == e.compressed && le.Uint64(p[12:]) == e.size
		}
		return uint64(le.Uint32(p[4:])) == e.compressed && uint64(le.Uint32(p[8:])) == e.size
	}
	plain := match(data)
	signed := len(data) >= 4 && le.Uint32(data) == descriptorSignature && match(data[4:])
	if plain == signed {
		return 0
	}
	if signed {
		return size + 4
	}
	return size
}

func (b *builder) addZIP(e *zipEntry) (zipRange, error) {
	// local has checked the offset against the pinned image and payload
	// accounting has checked the declared size against int64 limits.
	m := &payload{
		data: e.data, size: int64(e.size), crc: e.crc,
		stored: e.method == zip.Store, deflated: e.method == zip.Deflate,
	}
	n := memberData{info: e.info}
	if n.info.IsRegular() {
		n.file = m
		if m.stored {
			n.info.Size, n.info.SizeKnown = m.size, true
		}
	}
	entry, err := b.insert(e.name, n)
	return zipRange{start: int(e.offset), end: e.end, name: e.name, node: entry, payload: m}, err
}

type zipVerifier struct {
	stream deflateStream
	buf    []byte
}

// Non-file payloads must verify through EOF at capture. Only symbolic
// links may return nonempty text. Never allocate from a declared length.
func (v *zipVerifier) read(b *builder, m *payload) (string, error) {
	if err := b.check(); err != nil {
		return "", err
	}
	if m.stored {
		if err := m.verifyStore(b.ctx); err != nil {
			if canceled := b.check(); canceled != nil {
				return "", canceled
			}
			return "", malformed("ZIP metadata", err)
		}
		return string(m.data), nil
	}
	if m.size > math.MaxInt {
		return "", limit("link bytes")
	}
	if v.buf == nil {
		v.buf = make([]byte, 4096)
	}
	if err := v.stream.resetForCapture(b.ctx, m); err != nil {
		return "", malformed("deflate reset", err)
	}
	defer v.stream.decoder.Close()
	var target strings.Builder
	for {
		count, err := v.stream.read(v.buf)
		if canceled := b.check(); canceled != nil {
			return "", canceled
		}
		target.Write(v.buf[:count])
		if err == io.EOF {
			return target.String(), nil
		}
		if err != nil {
			return "", malformed("ZIP metadata", err)
		}
	}
}
