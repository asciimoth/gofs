package gofs

import (
	"fmt"

	"github.com/asciimoth/gofs/internal/fssupport"
)

// Effect describes what a failed operation changed on its public target.
type Effect uint8

const (
	EffectUnknown Effect = iota // The outcome on the target remains uncertain.
	EffectNone                  // The operation made no change to the target.
	EffectPartial               // Some requested changes are confirmed and others did not occur.
	EffectApplied               // The requested change occurred before failure.
)

// OpError describes a failed public operation. Code is nil or a documented
// sentinel safe to compare by value that describes the whole call. Err
// retains the underlying cause, which may be non-comparable or a join of
// multiple errors. Use [errors.As] to retrieve a cause by type.
type OpError struct {
	Op, Stage     string // Public operation and failing step.
	Path, NewPath Path   // Operands in caller order.
	Component     Path   // Failing virtual prefix, if known.
	Code          error
	Effect        Effect
	Err           error
}

// @ preserves e.ErrorMem()
// @ decreases

// Error formats the operation, virtual operands and available failure details.
func (e *OpError) Error() string {
	if e == nil {
		return "<nil *gofs.OpError>"
	}
	// @ unfold e.ErrorMem()
	parts := make([]string, 7)
	n := 0
	if e.Op != "" {
		parts[n] = e.Op
		n++
	}
	if e.Path.value != "" {
		parts[n] = fssupport.QuoteDiagnostic(e.Path.value, 0)
		n++
	}
	if e.NewPath.value != "" {
		parts[n] = fssupport.QuoteDiagnostic(e.NewPath.value, 0)
		n++
	}
	if e.Component.value != "" {
		parts[n] = "at " + fssupport.QuoteDiagnostic(e.Component.value, len("at "))
		n++
	}
	if e.Stage != "" {
		parts[n] = e.Stage
		n++
	}
	code := e.Code
	if code != nil {
		parts[n] = fmt.Sprint(code)
		n++
	}
	if e.Err != nil && !fssupport.SameError(code, e.Err) {
		parts[n] = fmt.Sprint(e.Err)
		// Different errors can carry the same text, for example a
		// portable permission error and the underlying native errno.
		if code == nil || parts[n] != parts[n-1] {
			n++
		}
	}
	// @ fold e.ErrorMem()
	return joinDiagnostic(parts[:n])
}

// @ preserves e.ErrorMem()

// Is matches the explicit code by identity. [errors.Is] also explores the cause.
func (e *OpError) Is(target error) bool {
	// @ unfold e.ErrorMem()
	matches := e != nil && e.Code != nil && fssupport.SameError(e.Code, target)
	// @ fold e.ErrorMem()
	return matches
}

// @ preserves e.ErrorMem()

// Unwrap returns the original cause for use with [errors.Is] and [errors.As].
func (e *OpError) Unwrap() error {
	if e == nil {
		return nil
	}
	// @ unfold e.ErrorMem()
	cause := e.Err
	// @ fold e.ErrorMem()
	return cause
}

const longDiagnostic = "filesystem operation failed (diagnostic exceeds maximum string length)"

// OpError assembles at most seven fields. Fields may share storage, so the
// joined message can exceed the maximum string length even if each field fits.
//
// @ requires len(parts) <= 7 && acc(parts)
// @ ensures acc(parts)
// @ decreases
func joinDiagnostic(parts []string) string {
	if len(parts) == 0 {
		return "filesystem operation failed"
	}
	separators := (len(parts) - 1) * len(fssupport.DiagnosticSeparator)
	remaining := maxPathLen - separators
	// @ invariant 0 <= i && i <= len(parts) && acc(parts)
	// @ invariant remaining >= 0 && remaining + diagnosticBytes(parts, i) == maxPathLen - separators
	// @ decreases len(parts)-i
	for i := 0; i < len(parts); i++ {
		if len(parts[i]) > remaining {
			return longDiagnostic
		}
		remaining -= len(parts[i])
	}
	// @ assert diagnosticBytes(parts, len(parts)) + (len(parts)-1)*len(fssupport.DiagnosticSeparator) <= maxPathLen
	return renderDiagnosticFields(parts)
}
