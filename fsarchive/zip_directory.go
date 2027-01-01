package fsarchive

import (
	"archive/zip"
	"encoding/binary"
	"io"
	"math"
	"time"
)

var le = binary.LittleEndian

const (
	endSignature        = 0x06054b50
	locatorSignature    = 0x07064b50
	end64Signature      = 0x06064b50
	centralSignature    = 0x02014b50
	localSignature      = 0x04034b50
	descriptorSignature = 0x08074b50
	descriptorFlag      = 1 << 3
	utf8Flag            = 1 << 11
)

type directoryRecord struct {
	start, size, count uint64
	zip64              bool
}

func badZIP(stage string) error { return malformed(stage, zip.ErrFormat) }

// An end signature can occur in a binary comment, even with a matching
// comment length. Check the bounds of each candidate before committing
// any budget or indexing any names. Reject ambiguous directory locations.
func (b *builder) centralDirectory(data []byte) (directoryRecord, error) {
	var d directoryRecord
	var failure error
	found := false
	last := len(data) - 22
	for end := last; end >= 0 && last-end <= math.MaxUint16; end-- {
		if le.Uint32(data[end:]) != endSignature {
			continue
		}
		comment := int(le.Uint16(data[end+20:]))
		if comment > last-end {
			continue
		}
		candidate, err := readDirectoryRecord(data, end)
		if comment < last-end {
			// A complete record followed by undeclared bytes is
			// overlong. Keep looking for a true end at EOF.
			if err == nil && failure == nil {
				failure = badZIP("ZIP suffix")
			}
			continue
		}
		if err != nil {
			failure = err
			continue
		}
		if found {
			return directoryRecord{}, badZIP("ambiguous ZIP end")
		}
		d, found = candidate, true
	}
	if !found {
		if failure == nil {
			failure = malformed("ZIP end", io.ErrUnexpectedEOF)
		}
		return directoryRecord{}, failure
	}
	if d.count > uint64(b.limits.MaxRecords) {
		return directoryRecord{}, limit("records")
	}
	// Every ZIP entry needs at least one node besides the root.
	if d.count > uint64(b.limits.MaxNodes) {
		return directoryRecord{}, limit("nodes")
	}
	if err := charge(&b.limits.MaxMetadataBytes, uint64(len(data))-d.start, "metadata"); err != nil {
		return directoryRecord{}, err
	}
	return d, nil
}

// Reconcile redundant legacy fields even when a ZIP64 locator is present.
func readDirectoryRecord(data []byte, end int) (directoryRecord, error) {
	e := data[end:]
	d := directoryRecord{
		start: uint64(le.Uint32(e[16:])),
		size:  uint64(le.Uint32(e[12:])),
		count: uint64(le.Uint16(e[10:])),
	}
	// A signature inside a correctly bounded legacy directory belongs
	// to the last record (for instance its comment), never to a locator.
	stop, ok := extent(end, d.start, d.size)
	if (!ok || stop != end) && end >= 20 && le.Uint32(data[end-20:]) == locatorSignature {
		var err error
		d, end, err = zip64Directory(data[:end], d)
		if err != nil {
			return directoryRecord{}, err
		}
		stop, ok = extent(end, d.start, d.size)
	}
	// A validated ZIP64 end and locator establish disk zero and the
	// entry count. Reconcile each legacy field independently, since
	// only some of them may have been replaced with sentinels.
	matches := func(field uint16, value uint64) bool {
		return uint64(field) == value || d.zip64 && field == math.MaxUint16
	}
	if !matches(le.Uint16(e[4:]), 0) || !matches(le.Uint16(e[6:]), 0) {
		return directoryRecord{}, unsupported("multi-disk ZIP")
	}
	if !matches(le.Uint16(e[8:]), d.count) || !matches(le.Uint16(e[10:]), d.count) {
		return directoryRecord{}, badZIP("ZIP disk count")
	}
	if !ok || stop != end || d.count > d.size/46 || d.count == 0 && d.size != 0 {
		return directoryRecord{}, badZIP("central extent")
	}
	// Reject impossible candidates in constant time. Walking every
	// candidate's records could scan the same directory many times.
	if d.count != 0 && le.Uint32(data[d.start:]) != centralSignature {
		return directoryRecord{}, badZIP("central header")
	}
	return d, nil
}

func zip64Directory(data []byte, old directoryRecord) (directoryRecord, int, error) {
	at := len(data) - 20
	loc := data[at:]
	if le.Uint32(loc[4:]) != 0 || le.Uint32(loc[16:]) != 1 {
		return old, 0, unsupported("multi-disk ZIP64")
	}
	start := le.Uint64(loc[8:])
	if _, ok := extent(at, start, 56); !ok {
		return old, 0, badZIP("ZIP64 locator")
	}
	e := data[start:at]
	if le.Uint32(e) != end64Signature || le.Uint64(e[4:]) != uint64(len(e)-12) {
		return old, 0, badZIP("ZIP64 end")
	}
	if le.Uint32(e[16:]) != 0 || le.Uint32(e[20:]) != 0 {
		return old, 0, unsupported("multi-disk ZIP64")
	}
	d := directoryRecord{start: le.Uint64(e[48:]), size: le.Uint64(e[40:]), count: le.Uint64(e[32:]), zip64: true}
	if le.Uint64(e[24:]) != d.count ||
		old.start != math.MaxUint32 && old.start != d.start ||
		old.size != math.MaxUint32 && old.size != d.size {
		return old, 0, badZIP("ZIP64 mismatch")
	}
	return d, int(start), nil
}

// ZIP64 extra fields appear in a prescribed order, with omitted slots
// for legacy fields that did not contain a sentinel.
type zipFields struct {
	size, compressed, offset, disk uint64
	wide, ntfs                     bool
	modified                       time.Time
}

func (z *zipFields) extras(data []byte, dosDate uint16) error {
	var seen bool
	z.wide = z.size == math.MaxUint32 || z.compressed == math.MaxUint32
	for len(data) != 0 {
		if len(data) < 4 {
			return badZIP("extra header")
		}
		key, n := le.Uint16(data), int(le.Uint16(data[2:]))
		data = data[4:]
		if n > len(data) {
			return badZIP("extra length")
		}
		field := data[:n]
		data = data[n:]
		switch key {
		case 1:
			if seen {
				return badZIP("duplicate ZIP64 extra")
			}
			seen = true
			for _, slot := range []*uint64{&z.size, &z.compressed, &z.offset} {
				if *slot == math.MaxUint32 {
					if len(field) < 8 {
						return badZIP("ZIP64 field")
					}
					*slot, field = le.Uint64(field), field[8:]
				}
			}
			if z.disk == math.MaxUint16 {
				if len(field) < 4 {
					return badZIP("ZIP64 disk field")
				}
				z.disk, field = uint64(le.Uint32(field)), field[4:]
			}
			if len(field) != 0 {
				return badZIP("ZIP64 extra length")
			}
		case 0x000d, 0x5855: // Unix and Info-ZIP Unix store access time first.
			if z.modified.IsZero() && len(field) >= 8 {
				z.modified = time.Unix(int64(le.Uint32(field[4:])), 0).UTC()
			}
		case 0x5455: // Extended timestamp. DOS local time alone has no known basis.
			if !z.ntfs && len(field) >= 5 && field[0]&1 != 0 {
				z.modified = extendedTime(le.Uint32(field[1:]), dosDate)
			}
		case 0x000a:
			if modified, ok := ntfsTime(field); ok {
				z.modified, z.ntfs = modified, true
			}
		}
	}
	if !seen && (z.wide || z.offset == math.MaxUint32 || z.disk == math.MaxUint16) {
		return badZIP("missing ZIP64 fields")
	}
	if z.disk != 0 {
		return unsupported("multi-disk ZIP entry")
	}
	return nil
}

// Extended timestamps traditionally use signed seconds. Some writers,
// including archive/zip, also encode dates through 2106 as uint32. Use
// that interpretation only when the local DOS date corroborates it.
// Local time can be one calendar day either side of UTC.
func extendedTime(seconds uint32, dosDate uint16) time.Time {
	if seconds > math.MaxInt32 && dosDate != 0 {
		t := time.Unix(int64(seconds), 0).UTC()
		for day := -1; day <= 1; day++ {
			y, m, d := t.AddDate(0, 0, day).Date()
			if uint16((y-1980)<<9|int(m)<<5|d) == dosDate {
				return t
			}
		}
	}
	return time.Unix(int64(int32(seconds)), 0).UTC()
}

// NTFS extras begin with four reserved bytes, then tagged attributes.
// Attribute 1 holds three times in 100 ns ticks since 1601, modification
// first. Skip unknown attributes without reading past this extra field.
func ntfsTime(field []byte) (time.Time, bool) {
	if len(field) < 4 {
		return time.Time{}, false
	}
	for attrs := field[4:]; len(attrs) >= 4; {
		tag, size := le.Uint16(attrs), int(le.Uint16(attrs[2:]))
		attrs = attrs[4:]
		if size > len(attrs) {
			break
		}
		if tag == 1 && size == 24 {
			ticks := le.Uint64(attrs)
			return time.Unix(int64(ticks/1e7)-11644473600, int64(ticks%1e7)*100).UTC(), true
		}
		attrs = attrs[size:]
	}
	return time.Time{}, false
}
