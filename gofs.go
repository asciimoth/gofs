// Package gofs provides rooted filesystem views with byte-preserving paths.
// Use [NewMemory] for an empty in-memory tree or [OpenLocal] to bind a host
// directory on Linux or Windows. Both return an [FS] whose root is [Root].
//
// Parse external input with [ParsePath]. Paths are absolute within the view,
// and lookups never follow symbolic links. [FS.Lstat] reports a final link
// itself. The zero [OpenOptions] opens an existing file for reading.
//
// Close each file, directory cursor and subview independently. Closing the
// parent view leaves those handles usable. Check close errors, and use
// [Classify] to determine what a failed operation may have changed.
package gofs
