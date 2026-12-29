package native

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

func validHostInput(s string) bool {
	return s != "" && strings.IndexByte(s, 0) < 0
}

// Adding a prefix can exceed the maximum string length. Confine recovery
// to Join's length check and allocation.
func joinHostParts(parts ...string) (s string, err error) {
	defer func() {
		if recover() != nil {
			s, err = "", fssupport.PathTooLong(gofs.ErrInvalidPath)
		}
	}()
	return strings.Join(parts, ""), nil
}

// FromHostPath converts a literal native path to a virtual [gofs.Path].
// On Linux and Windows, use the result with the full local view from
// [OpenLocal] with an empty root. On macOS conversion works even though
// [OpenLocal] returns [gofs.ErrNotSupported].
// A [gofs.Path] carries no information about the view that will interpret it.
//
// Relative paths start at the process working directory. On Linux, the
// kernel supplies its spelling even when PWD names a symlink. An absolute
// path needs no working directory.
//
// Cleaning collapses separators and resolves . and .. lexically, without
// looking up entries or following symlinks. A trailing separator does not
// require a directory. Empty input and embedded NUL give [gofs.ErrInvalidPath].
// Use [ExpandHostPath] for environment variables and a leading tilde.
//
// On Linux and macOS only / separates names. Cleaning preserves the exact
// bytes of each remaining name, including its Unicode spelling.
//
// On Windows either separator works. C:\work maps to /diskC/work. A single
// leading separator uses the current drive. Drive-relative paths like C:work give
// [gofs.ErrNotSupported] if the drive is not current. UNC paths give
// [gofs.ErrNotSupported]. Device paths and the NT prefix \??\ give
// [gofs.ErrInvalidPath]. The drive letter is normalized to uppercase. Only the
// names left after cleaning are checked against the Windows name rules.
//
// On Plan 9, device paths starting with # give [gofs.ErrNotSupported].
func FromHostPath(s string) (gofs.Path, error) {
	if runtime.GOOS == "windows" {
		return winFromHostPath(s, hostWorkingDir)
	}
	if !validHostInput(s) {
		return gofs.Path{}, gofs.ErrInvalidPath
	}
	if !filepath.IsAbs(s) {
		dir, err := hostWorkingDir()
		if err != nil {
			return gofs.Path{}, err
		}
		s, err = joinHostParts(dir, "/", s)
		if err != nil {
			return gofs.Path{}, err
		}
	}
	// On Plan 9 either the input or the working directory can name a
	// device. Reject its prefix before .. can erase it.
	if runtime.GOOS == "plan9" && s[0] == '#' {
		return gofs.Path{}, gofs.ErrNotSupported
	}
	return gofs.ParsePath(filepath.Clean(s))
}

// On Unix os.Getwd can stat PWD and walk parent directories.
// Use the kernel spelling but retain os.Getwd's error context.
func hostWorkingDir() (string, error) {
	dir, err := syscall.Getwd()
	return dir, os.NewSyscallError("getwd", err)
}

// ToHostPath returns the absolute native spelling of a path in the full
// local view (see [FromHostPath]). It does no lookup or expansion.
// A zero [gofs.Path] gives [gofs.ErrInvalidPath].
//
// On Windows the synthetic root has no host spelling ([gofs.ErrNotSupported]).
// Other Windows paths must start with an exact drive name such as /diskC
// or conversion gives [gofs.ErrInvalidPath]. The remaining components must pass
// the Windows name checks. Conversion does not check drive availability.
func ToHostPath(p gofs.Path) (string, error) {
	if !p.IsValid() {
		return "", gofs.ErrInvalidPath
	}
	if runtime.GOOS == "windows" {
		return winToHostPath(p)
	}
	return p.String(), nil
}
