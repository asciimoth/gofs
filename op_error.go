package gofs

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf8"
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
		parts[n] = quoteDiagnostic(e.Path.value, 0)
		n++
	}
	if e.NewPath.value != "" {
		parts[n] = quoteDiagnostic(e.NewPath.value, 0)
		n++
	}
	if e.Component.value != "" {
		parts[n] = "at " + quoteDiagnostic(e.Component.value, len("at "))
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
	if e.Err != nil && !sameError(code, e.Err) {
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
	matches := e != nil && e.Code != nil && sameError(e.Code, target)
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

// sameError compares error identities without invoking caller-defined methods.
// A struct error may contain an interface holding an uncomparable value.
// @ decreases
func sameError(a, b error) bool {
	// A cancellation cause can nest arbitrary values in interface fields.
	// Comparing it to a different sentinel type needs no recursive inspection.
	if !sameErrorType(a, b) {
		return false
	}
	return comparableError(a) && comparableError(b) && a == b
}

// @ requires ctx != nil
// @ ensures failure != nil && isComparable(failure)
func contextError(ctx context.Context, op string, path Path, err error) (failure error) {
	if cause := context.Cause(ctx); cause != nil && !sameError(cause, err) {
		err = errors.Join(err, cause)
	}
	return &OpError{Op: op, Path: path, Stage: "context", Effect: EffectNone, Err: err}
}

const longDiagnostic = "filesystem operation failed (diagnostic exceeds maximum string length)"
const diagnosticSeparator = ": "
const longOperandDiagnostic = "<operand exceeds maximum diagnostic length>"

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
	separators := (len(parts) - 1) * len(diagnosticSeparator)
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
	// @ assert diagnosticBytes(parts, len(parts)) + (len(parts)-1)*len(diagnosticSeparator) <= maxPathLen
	return renderDiagnosticFields(parts)
}

// Each input byte needs at most four bytes inside a Go quoted string. For
// very large operands, measure the exact escaping before allocating a result.
//
// @ requires 0 <= prefixLen && prefixLen <= maxPathLen - len(longOperandDiagnostic)
// @ ensures len(result) + prefixLen <= maxPathLen
// @ decreases
func quoteDiagnostic(s string, prefixLen int) (result string) {
	text, ok := boundedQuote(s, maxPathLen-prefixLen)
	if !ok {
		return longOperandDiagnostic
	}
	return text
}

// @ requires 0 <= limit && limit <= maxPathLen
// @ ensures ok ==> len(text) == strconv.ContentLen(s)+2 && len(text) <= limit
// @ ensures !ok ==> text == ""
// @ decreases
func boundedQuote(s string, limit int) (text string, ok bool) {
	if limit < 2 {
		return "", false
	}
	budget := limit - 2
	if len(s) > budget/4 && !quotedContentFits(s, budget) {
		return "", false
	}
	return renderQuote(s)
}

// @ requires budget >= 0
// @ ensures fits == (strconv.ContentLen(old(s)) <= old(budget))
// @ decreases
func quotedContentFits(s string, budget int) (fits bool) {
	scratch := make([]byte, 0, 12) // two quotes and a ten-byte Unicode escape
	// @ ghost initialSize := strconv.ContentLen(s)
	// @ ghost initialBudget := budget
	// @ invariant budget >= 0 && acc(scratch[:cap(scratch)])
	// @ invariant initialSize - strconv.ContentLen(s) == initialBudget - budget
	// @ decreases len(s)
	for len(s) != 0 {
		_, width := utf8.DecodeRuneInString(s)
		// @ strconv.SplitFirstRune(s, width)
		escaped := strconv.AppendQuote(scratch, s[:width])
		size := len(escaped) - 2
		if size > budget {
			return false
		}
		budget -= size
		s = s[width:]
	}
	return true
}
