package gofs

import (
	"net/url"
	"strings"

	"github.com/asciimoth/gofs/internal/fssupport"
)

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

// Even a joined length that fits in int can exceed the runtime's maximum
// single allocation. Error must still produce a printable diagnostic.
func renderDiagnosticFields(parts []string) (text string) {
	defer func() {
		if recover() != nil {
			text = longDiagnostic
		}
	}()
	return strings.Join(parts, fssupport.DiagnosticSeparator)
}
