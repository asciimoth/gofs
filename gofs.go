// Package gofs provides rooted filesystem views with byte-preserving paths.
// Use [NewMemory] for an empty in-memory tree or [OpenLocal] to bind a host
// directory on Linux or Windows. On Linux, [OpenLocalFromFile] also accepts
// an open directory. Each returns an [FS] whose root is [Root].
//
// Parse virtual paths with [ParsePath]. [FromHostPath] and [ToHostPath]
// convert literal native filenames for the full local root. [ExpandHostPath]
// also expands a leading tilde and environment variables. These conversions
// work on macOS even though [OpenLocal] returns [ErrNotSupported] there.
// Paths are absolute within the view. Use [Path.Translate] to convert
// between views whose roots are known in a common tree. [FS] lookups
// never follow symbolic links. [FS.Lstat] reports a final link itself.
// The zero [OpenOptions] opens an existing file for reading.
//
// Close each file, directory cursor and subview independently. Closing the
// parent view leaves those handles usable. Check close errors, and use
// [Classify] to determine what a failed operation may have changed.
package gofs
