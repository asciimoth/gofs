package fssupport

import (
	"fmt"
	"strconv"
)

// fmt builds its own byte buffer after quoting succeeds. Its growth can
// exceed the runtime allocation limit even when the message fits in int.
// Callers pass a code with a short, fixed message.
func WrapInvalidOperand(code error, quoted string) (err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("%w: %s", code, LongOperandDiagnostic)
		}
	}()
	return fmt.Errorf("%w: %s", code, quoted)
}

func PathTooLong(code error) error {
	return fmt.Errorf("%w: joined path exceeds maximum string length", code)
}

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
