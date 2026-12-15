package gofs

import (
	"io/fs"
	"time"
)

// Kind identifies the type of a directory entry.
type Kind uint8

const (
	KindUnknown Kind = iota // No entry was observed. Successful lookups report a concrete kind.
	KindFile
	KindDirectory
	KindSymlink
	KindOther // A known entry of another type, such as a FIFO.
)

// Entry pairs a child name with its metadata snapshot.
type Entry struct {
	Name Name
	Info Info
}

// Info describes an entry. Each Known flag reports whether its corresponding
// field was observed, even if that field's value is zero. SizeKnown means
// the backend reported a size. A generated file can deliver more bytes,
// even when it reports zero. Read through EOF for the complete contents.
//
// Use Kind or the Info methods to check the entry type. Mode, when known,
// includes type and permission bits. An unknown zero Mode also passes
// Mode.IsRegular(). Owner and Group have separate presence flags.
type Info struct {
	Kind         Kind
	Size         int64
	SizeKnown    bool
	ModTime      time.Time
	ModTimeKnown bool
	Mode         Mode
	ModeKnown    bool
	Owner, Group OptionalPrincipal

	// MountProtected marks a namespace boundary, including a Windows drive root.
	MountProtected bool
}

// @ decreases
// @ pure

// IsRegular reports whether the entry is a regular file.
func (i Info) IsRegular() bool { return i.Kind == KindFile }

// @ decreases
// @ pure

// IsDir reports whether the entry is a directory.
func (i Info) IsDir() bool { return i.Kind == KindDirectory }

// @ decreases
// @ pure

// IsSymlink reports whether the entry is a symbolic link.
func (i Info) IsSymlink() bool { return i.Kind == KindSymlink }

// Mode uses the standard filesystem type and permission bits.
type Mode = fs.FileMode
