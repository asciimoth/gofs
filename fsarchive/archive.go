// Package fsarchive opens tar, single-member tar.gz and single-disk ZIP
// images as immutable [gofs.FS] views. ZIP supports Store and Deflate.
// No member name or link target is passed to the host filesystem.
//
// [Open] captures the image in private memory. The view supplies missing
// parent directories and lists children in byte order. Duplicate entries
// and non-directory parents invalidate the entire image. Symbolic links
// retain their literal targets. Tar hard links share the original file's
// contents, metadata and [gofs.FileID] within a capture.
//
// Stored permissions describe the archive. They grant no authority.
// Valid mutations, including Open with Create or Write, fail with
// [gofs.ErrPermission] before lookup.
package fsarchive

import (
	"context"
	"io"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// Format selects the decoder explicitly. There is no automatic detection.
type Format uint8

const (
	Tar     Format = 1
	TarGzip Format = 2
	ZIP     Format = 3
)

// Limits apply to one capture, including all its subviews. Each zero
// selects the indicated default. Negative limits are invalid. Byte counts
// describe data, excluding allocator overhead and decoder workspaces.
type Limits struct {
	MaxInputBytes    int64 // Source bytes, 64 MiB.
	MaxSpoolBytes    int64 // Retained bytes (inflated for TarGzip), 256 MiB.
	MaxRecords       int64 // Physical members including tar controls, 100,000.
	MaxNodes         int64 // Root, synthetic directories and all entries, 200,000.
	MaxNameBytes     int64 // Sum of effective member names, 16 MiB.
	MaxMetadataBytes int64 // Tar headers and controls or ZIP headers, descriptors, extras and comments, 64 MiB.
	MaxDepth         int64 // Components per member or hard link target, 256.
	MaxLinkBytes     int64 // Bytes per link target, 64 KiB.
	MaxMemberBytes   int64 // Logical bytes per payload, 256 MiB.
	MaxTotalBytes    int64 // Logical bytes across payloads, 1 GiB.
	MaxDecoders      int64 // Simultaneous Deflate streams, 64.
}

// @ decreases
// @ pure
func (l Limits) valid() bool {
	return l.MaxInputBytes >= 0 && l.MaxSpoolBytes >= 0 && l.MaxRecords >= 0 &&
		l.MaxNodes >= 0 && l.MaxNameBytes >= 0 && l.MaxMetadataBytes >= 0 &&
		l.MaxDepth >= 0 && l.MaxLinkBytes >= 0 && l.MaxMemberBytes >= 0 &&
		l.MaxTotalBytes >= 0 && l.MaxDecoders >= 0
}

// @ requires ErrInvalidOptions != nil && isComparable(ErrInvalidOptions)
// @ ensures ctx == nil || src == nil || format < Tar || format > ZIP || !limits.valid() ==> err == ErrInvalidOptions
// @ ensures (root == nil) == (err != nil)
// @ ensures err == nil ==> ctx != nil && src != nil && Tar <= format && format <= ZIP && limits.valid()
// @ ensures err == nil ==> root.viewState()

// Open captures src in memory and returns a read-only view. It reads through
// EOF on success and may read one byte past the input limit. The caller owns
// src and can reuse or close it as soon as Open returns. Cancellation cannot
// interrupt a blocked source Read.
//
// Close each view, file and directory cursor independently. Only regular
// files can be opened. Mode bits describe the producer's permissions.
// Tar and ZIP Store files implement [io.Seeker] and [io.ReaderAt] and
// support parallel positioned reads. Tar has no payload checksum. Store
// files are verified on first open. ZIP Deflate files are sequential and
// have no known size. Read through EOF to verify their length and CRC.
//
// Use [gofs.Classify] to distinguish [ErrFormat], [ErrLimit] and
// [gofs.ErrNotSupported]. Source read errors retain their original cause
// and classify with a nil code and [gofs.EffectNone].
func Open(ctx context.Context, src io.Reader, format Format, limits Limits) (root gofs.FS, err error) {
	if fssupport.NilContext(ctx) || nilReader(src) || format < Tar || format > ZIP || !limits.valid() {
		return nil, gofs.ErrInvalidOptions
	}
	return capture(ctx, src, format, limits)
}

// A view observes closure at one atomic load. Apply policy before walking
// even the first component, including for Read + Create.
//
// @ requires ErrClosed != nil && ErrPermission != nil && isComparable(ErrClosed) && isComparable(ErrPermission)
// @ ensures (err == nil) == (live && !deny)
// @ ensures !live ==> err == ErrClosed
// @ ensures live && deny ==> err == ErrPermission
func archiveAccess(live, deny bool) (err error) {
	if !live {
		return gofs.ErrClosed
	}
	if deny {
		return gofs.ErrPermission
	}
	return nil
}
