package gofs

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// fmt builds its own byte buffer after quoting succeeds. Its growth can
// exceed the runtime allocation limit even when the message fits in int.
// Callers pass a code with a short, fixed message.
func wrapInvalidOperand(code error, quoted string) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: %s", code, longOperandDiagnostic)
		}
	}()
	return fmt.Errorf("%w: %s", code, quoted)
}

func pathTooLong() error {
	return fmt.Errorf("%w: joined path exceeds maximum string length", ErrInvalidPath)
}

// Build the byte spellings from the standard library. Slashes separate path
// components and cannot occur inside a valid Name.
var asciiBytes = func() (table [256]string) {
	for i := range table {
		table[i] = url.PathEscape(string([]byte{byte(i)}))
	}
	table['/'] = "/"
	return table
}()

func asciiByte(c byte) string { return asciiBytes[c] }

func renderQuote(s string) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	// Short operands need only the final string allocation.
	var scratch [128]byte
	return string(strconv.AppendQuote(scratch[:0], s)), true
}

// Even a joined length that fits in int can exceed the runtime's maximum
// single allocation. Error must still produce a printable diagnostic.
func renderDiagnosticFields(parts []string) (text string) {
	defer func() {
		if recover() != nil {
			text = longDiagnostic
		}
	}()
	return strings.Join(parts, diagnosticSeparator)
}
