package fssupport

import (
	"math"
	"strconv"
	"unicode/utf8"
)

// Each input byte needs at most four bytes inside a Go quoted string. For
// very large operands, measure the exact escaping before allocating a result.
//
// @ requires 0 <= prefixLen && prefixLen <= maxPathLen - len(LongOperandDiagnostic)
// @ ensures len(result) + prefixLen <= maxPathLen
// @ decreases
func QuoteDiagnostic(s string, prefixLen int) (result string) {
	text, ok := BoundedQuote(s, math.MaxInt-prefixLen)
	if !ok {
		return LongOperandDiagnostic
	}
	return text
}

// @ requires 0 <= limit && limit <= maxPathLen
// @ ensures ok ==> len(text) == strconv.ContentLen(s)+2 && len(text) <= limit
// @ ensures !ok ==> text == ""
// @ decreases
func BoundedQuote(s string, limit int) (text string, ok bool) {
	if limit < 2 {
		return "", false
	}
	budget := limit - 2
	if len(s) > budget/4 && !QuotedContentFits(s, budget) {
		return "", false
	}
	return renderQuote(s)
}

// @ requires budget >= 0
// @ ensures fits == (strconv.ContentLen(old(s)) <= old(budget))
// @ decreases
func QuotedContentFits(s string, budget int) (fits bool) {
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

const DiagnosticSeparator = ": "
const LongOperandDiagnostic = "<operand exceeds maximum diagnostic length>"
