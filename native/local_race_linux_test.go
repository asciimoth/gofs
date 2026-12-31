package native_test

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

// The exchange has no vacant interval. Mkdir retains its selected parent,
// while both file creates submit the full path from the view root. A link
// at submission can give an uncertain effect even with both trees intact.
func unixMoveOutcomes(op string, link bool) (concurrent, afterSelection []string) {
	replacement, submitted := "B", "B"
	if link {
		replacement, submitted = "symlink", "insert refused"
	}
	concurrent = []string{"A", replacement, "scope refusal", "lookup EAGAIN"}
	switch op {
	case "Open":
		if link {
			concurrent = append(concurrent, "scope then link")
		} else {
			concurrent = append(concurrent, "scope then file")
		}
	case "Create", "Exclusive":
		afterSelection = []string{submitted}
		concurrent = append(concurrent, "insert scope refusal")
		if link {
			concurrent = append(concurrent, submitted)
		}
		if op == "Create" {
			concurrent = append(concurrent, "vacancy and scope")
			if link {
				concurrent = append(concurrent, "vacancy then link")
			}
		}
	case "Mkdir":
		afterSelection = []string{"A"}
	}
	return concurrent, afterSelection
}

func unixMoveRefusal(op *gofs.OpError) string {
	code, effect := op.Code, op.Effect
	if effect == gofs.EffectNone {
		switch {
		case code == gofs.ErrSymlink && op.Err == unix.ELOOP:
			return "symlink"
		case code == gofs.ErrEscape && op.Err == unix.EXDEV:
			return "scope refusal"
		case code == nil && op.Err == unix.EAGAIN:
			return "lookup EAGAIN"
		}
	}
	if code != nil {
		return ""
	}
	// The exchange can separate kernel admission from confirmation.
	// Disagreeing lookups preserve the native causes without assigning
	// either portable code. No mutation has been submitted yet.
	if effect == gofs.EffectNone {
		switch op.Stage {
		case "open existing file":
			if op.Err == unix.EXDEV {
				return "scope then file"
			}
		case "confirm lookup":
			switch {
			case errors.Is(op.Err, unix.EXDEV) && errors.Is(op.Err, unix.ELOOP):
				return "scope then link"
			case errors.Is(op.Err, unix.ENOENT) && errors.Is(op.Err, unix.EXDEV):
				return "vacancy and scope"
			case errors.Is(op.Err, unix.ENOENT) && errors.Is(op.Err, unix.ELOOP):
				return "vacancy then link"
			}
		}
	}
	if effect == gofs.EffectUnknown && op.Stage == "insert" {
		if op.Err == unix.ELOOP {
			return "insert refused"
		}
		if op.Err == unix.EXDEV || op.Err == unix.EAGAIN {
			return "insert scope refusal"
		}
	}
	return ""
}

func unixExchange(t *testing.T, slot, peer string) func() error {
	return func() error { return unix.Renameat2(unix.AT_FDCWD, slot, unix.AT_FDCWD, peer, unix.RENAME_EXCHANGE) }
}
