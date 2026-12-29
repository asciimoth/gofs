package gofs

import (
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/asciimoth/gofs/internal/fssupport"
)

func TestAppendedLen(t *testing.T) {
	for _, tc := range []struct{ prefix, name, want int }{
		{0, math.MaxInt - 1, math.MaxInt},
		{0, math.MaxInt, -1},
		{math.MaxInt - 2, 1, math.MaxInt},
		{math.MaxInt - 1, 1, -1},
		{-1, 1, -1},
	} {
		if got := appendedLen(tc.prefix, tc.name); got != tc.want {
			t.Errorf("appendedLen(%d, %d) = %d, want %d", tc.prefix, tc.name, got, tc.want)
		}
	}
}

func FuzzAppendedLen(f *testing.F) {
	f.Add(-1, 0)
	f.Add(0, math.MaxInt-1)
	f.Add(1, math.MaxInt-1)
	f.Add(2, math.MaxInt-1)
	f.Fuzz(func(t *testing.T, prefix, name int) {
		if name < 0 {
			return
		}
		want := -1
		if prefix >= 0 {
			sum := uint64(prefix) + 1 + uint64(name)
			if sum <= math.MaxInt {
				want = int(sum)
			}
		}
		if got := appendedLen(prefix, name); got != want {
			t.Fatalf("appendedLen(%d, %d) = %d, want %d", prefix, name, got, want)
		}
	})
}

func FuzzQuotedContentFits(f *testing.F) {
	for _, s := range []string{"", "abc", "\x00", "\xff", "\u0080", "\U0010ffff", "\n\t\"\\", "é界🙂", "a\xff界"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		size := len(strconv.Quote(s)) - 2
		if !fssupport.QuotedContentFits(s, size) || (size > 0 && fssupport.QuotedContentFits(s, size-1)) {
			t.Errorf("wrong diagnostic boundary for %q (escaped content length %d)", s, size)
		}
	})
}

func FuzzEncodingLimit(f *testing.F) {
	for _, s := range []string{"", "a", "/+%", "\xff", "a/b c\n", "雪"} {
		f.Add(s, uint16(0))
		f.Add(s, uint16(len(s)))
	}
	f.Fuzz(func(t *testing.T, s string, budget uint16) {
		// Slashes survive as separators even in an arbitrary link target.
		ascii := strings.ReplaceAll(url.PathEscape(s), "%2F", "/")
		quoted := strconv.Quote(s)
		for _, limit := range []int{int(budget), len(ascii), max(0, len(ascii)-1), len(quoted), len(quoted) - 1} {
			checkEncodingBudget(t, s, limit, ascii, boundedASCII)
			checkEncodingBudget(t, s, limit, quoted, fssupport.BoundedQuote)
		}
	})
}

func checkEncodingBudget(t *testing.T, raw string, limit int, want string, encode func(string, int) (string, bool)) {
	t.Helper()
	fits := len(want) <= limit
	if !fits {
		want = ""
	}
	if got, ok := encode(raw, limit); ok != fits || got != want {
		t.Fatalf("encoding %q within %d bytes = %q, %t, want %q, %t", raw, limit, got, ok, want, fits)
	}
}

func TestReserveUnrepresentableJoinedPath(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("MaxInt exceeds the runtime allocation limit on 64-bit targets")
	}
	var path strings.Builder
	if fssupport.ReserveString(&path, math.MaxInt) {
		t.Fatal("unexpectedly reserved MaxInt bytes")
	}
}

func TestUnrepresentableComponentSlice(t *testing.T) {
	names, err := allocateNames(math.MaxInt)
	if names != nil || !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("allocateNames(MaxInt) returned %d names, %v", len(names), err)
	}
}

func TestUnrepresentableTextSlice(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("MaxInt bytes can be allocatable on 32-bit targets")
	}
	if text, ok := fssupport.AllocateText(math.MaxInt); ok || text != nil {
		t.Fatalf("allocateText(MaxInt) returned %d bytes, %v", len(text), ok)
	}
}

func TestDiagnosticPrefixBudget(t *testing.T) {
	// The prefix is accounted for without allocating it. Escaping the
	// operand takes more space than its raw bytes.
	raw := strings.Repeat("\xff", 16)
	want := strconv.Quote(raw)
	prefix := maxPathLen - len(want)
	if got := fssupport.QuoteDiagnostic(raw, prefix); got != want {
		t.Fatalf("exact fit = %q, want %q", got, want)
	}
	if got := fssupport.QuoteDiagnostic(raw, prefix+1); got != fssupport.LongOperandDiagnostic {
		t.Fatalf("overflow = %q, want fallback", got)
	}
}

func TestEncodingLimit(t *testing.T) {
	for _, test := range []struct {
		raw              string
		limit            int
		quote, ascii     string
		quoteOK, asciiOK bool
	}{
		{"", 0, "", "", false, true},
		{"", 2, "\"\"", "", true, true},
		{"abc", 2, "", "", false, false},
		{"/+%", 4, "", "", false, false},
		{"/+%", 5, "\"/+%\"", "/+%25", true, true},
		{"\xff", 2, "", "", false, false},
		{"\xff", 3, "", "%FF", false, true},
		{"\xff", 6, "\"\\xff\"", "%FF", true, true},
	} {
		if text, ok := fssupport.BoundedQuote(test.raw, test.limit); text != test.quote || ok != test.quoteOK {
			t.Errorf("boundedQuote(%q, %d) = %q, %v", test.raw, test.limit, text, ok)
		}
		if text, ok := boundedASCII(test.raw, test.limit); text != test.ascii || ok != test.asciiOK {
			t.Errorf("boundedASCII(%q, %d) = %q, %v", test.raw, test.limit, text, ok)
		}
	}
}
