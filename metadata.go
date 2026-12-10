package gofs

import (
	"io/fs"
	"time"
)

// Kind identifies the type of a directory entry.
type Kind uint8

const (
	KindFile Kind = iota
	KindDirectory
	KindSymlink
	KindOther
)

// Entry pairs a child name with its metadata snapshot.
type Entry struct {
	Name Name
	Info Info
}

// Info describes an entry. Each Known flag reports whether its corresponding
// field was observed, even if that field's value is zero. Mode, when known,
// includes type and permission bits. Owner and Group have separate presence
// flags.
type Info struct {
	Kind         Kind
	Size         int64
	SizeKnown    bool
	ModTime      time.Time
	ModTimeKnown bool
	Mode         Mode
	ModeKnown    bool
	Owner, Group OptionalPrincipal
}

// Mode uses the standard filesystem type and permission bits.
type Mode = fs.FileMode
