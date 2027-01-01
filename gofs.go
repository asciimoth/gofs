// Package gofs defines rooted filesystem views with byte-preserving paths.
// The mem, native and fsarchive subpackages provide filesystem implementations.
//
// Parse virtual paths with [ParsePath]. Paths are absolute within the view.
// Use [Path.Translate] to convert between views whose roots are known in a
// common tree. [FS] lookups never follow symbolic links. [FS.Lstat] reports
// a final link itself. The zero [OpenOptions] opens an existing file for reading.
//
// Close each file, directory cursor and subview independently. Closing the
// parent view leaves those handles usable. Check close errors, and use
// [Classify] to determine what a failed operation may have changed.
package gofs
