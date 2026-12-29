package native

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/fssupport"
)

// ExpandHostPath is [FromHostPath] with one round of expansion. It recognizes
// ~ as the first component and replaces it with the absolute home directory.
// It leaves ~user literal.
//
// Windows recognizes %NAME% within a single component. Names must be valid
// UTF-8 and fit in 32,767 UTF-16 code units. Unmatched percent signs and %%
// stay literal.
//
// Other systems recognize $NAME and ${NAME}. An unbraced name starts with
// an ASCII letter or underscore and may also contain digits. Braces allow
// other characters in the name. Empty or unclosed braces give [gofs.ErrInvalidPath].
//
// Empty input, embedded NUL, unset variables and expansions too large for
// a Go string give [gofs.ErrInvalidPath]. An empty value contributes no bytes.
// The expanded path must also be valid.
//
// Expansion never runs a shell or reinterprets variable values. Only expand
// input you trust to read the process environment. Use [FromHostPath] for
// literal filenames, including [ToHostPath] results.
func ExpandHostPath(s string) (gofs.Path, error) {
	// Check the expression before consulting the home or environment.
	// FromHostPath checks the result separately after substitution.
	if !validHostInput(s) {
		return gofs.Path{}, gofs.ErrInvalidPath
	}
	var home string
	if s[0] == '~' && (len(s) == 1 || os.IsPathSeparator(s[1])) {
		var err error
		home, err = hostHomeDir()
		if err != nil {
			return gofs.Path{}, err
		}
		s = s[1:]
	}
	expanded, err := expandHostEnv(home, s, runtime.GOOS == "windows")
	if err != nil {
		return gofs.Path{}, err
	}
	return FromHostPath(expanded)
}

// os.Expand silently drops malformed braces and treats $5 as a shell
// parameter. Neither is appropriate when selecting a filename.
func expandHostEnv(home, s string, windows bool) (string, error) {
	marker := byte('$')
	if windows {
		marker = '%'
	}
	if s == "" {
		return home, nil
	}
	// Measure before allocating. A slice of parts would grow with every
	// reference, even when the same short variable occurs many times.
	// Cache each value so the two scans see the same environment.
	values := make(map[string]string)
	size := len(home)
	err := scanHostEnv(s, marker, func(literal, name string) error {
		value, ok := values[name]
		if !ok && name != "" {
			value, ok = os.LookupEnv(name)
			if !ok {
				return unsetHostVariable(name)
			}
			values[name] = value
		}
		if len(literal) > math.MaxInt-size || len(value) > math.MaxInt-size-len(literal) {
			return fssupport.PathTooLong(gofs.ErrInvalidPath)
		}
		size += len(literal) + len(value)
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(values) == 0 {
		if home == "" {
			return s, nil
		}
		return joinHostParts(home, s)
	}
	var out strings.Builder
	if !fssupport.ReserveString(&out, size) {
		return "", fssupport.PathTooLong(gofs.ErrInvalidPath)
	}
	out.WriteString(home)
	err = scanHostEnv(s, marker, func(literal, name string) error {
		out.WriteString(literal)
		out.WriteString(values[name])
		return nil
	})
	return out.String(), err
}

// The key comes from the expression and can be arbitrarily long even
// when the host limits environment entries. Bound its quoted diagnostic.
func unsetHostVariable(name string) error {
	code := fmt.Errorf("%w: unset environment variable", gofs.ErrInvalidPath)
	prefixLen := len(code.Error()) + len(fssupport.DiagnosticSeparator)
	return fssupport.WrapInvalidOperand(code, fssupport.QuoteDiagnostic(name, prefixLen))
}

// Visit each reference with the literal text preceding it. A final
// literal has an empty name, which cannot name a variable.
func scanHostEnv(s string, marker byte, visit func(literal, name string) error) error {
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] != marker {
			continue
		}
		name, width, err := hostEnvName(s[i+1:], marker == '%')
		if err != nil {
			return err
		}
		if name != "" {
			if err := visit(s[start:i], name); err != nil {
				return err
			}
			start = i + width + 1
		}
		i += width
	}
	if start < len(s) {
		return visit(s[start:], "")
	}
	return nil
}

// Parse the bytes after a marker. An empty name leaves the text literal.
func hostEnvName(s string, windows bool) (name string, width int, err error) {
	if windows {
		// A literal percent in one component (100%\%NAME%) must not
		// consume the marker in the next one.
		i := strings.IndexAny(s, `%/\`)
		if i < 0 || s[i] != '%' {
			return "", 0, nil
		}
		if !validWindowsEnvName(s[:i]) {
			return "", 0, gofs.ErrInvalidPath
		}
		return s[:i], i + 1, nil
	}
	if strings.HasPrefix(s, "{") {
		name, _, closed := strings.Cut(s[1:], "}")
		if !closed || name == "" {
			return "", 0, gofs.ErrInvalidPath
		}
		return name, len(name) + 2, nil
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
		digit := '0' <= c && c <= '9'
		if !(letter || c == '_' || i > 0 && digit) {
			return s[:i], i, nil
		}
	}
	return s, len(s), nil
}

// A lossy conversion or a truncated key can select a different variable.
// The native string's byte count must fit in 16 bits. UTF-8 byte length
// already bounds the UTF-16 unit count for short names.
func validWindowsEnvName(name string) bool {
	const maxUnits = 32767
	if !utf8.ValidString(name) {
		return false
	}
	if len(name) <= maxUnits {
		return true
	}
	units := 0
	for _, r := range name {
		units++
		if r > 0xffff {
			units++
		}
		if units > maxUnits {
			return false
		}
	}
	return true
}
