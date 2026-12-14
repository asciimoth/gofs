package gofs

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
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

func FuzzQuotedContentFits(f *testing.F) {
	for _, s := range []string{"", "abc", "\x00", "\xff", "\u0080", "\U0010ffff", "\n\t\"\\", "é界🙂", "a\xff界"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		size := len(strconv.Quote(s)) - 2
		if !quotedContentFits(s, size) || (size > 0 && quotedContentFits(s, size-1)) {
			t.Errorf("wrong diagnostic boundary for %q (escaped content length %d)", s, size)
		}
	})
}

func TestReserveUnrepresentableJoinedPath(t *testing.T) {
	if strconv.IntSize != 64 {
		t.Skip("MaxInt exceeds the runtime allocation limit on 64-bit targets")
	}
	var path strings.Builder
	if reserveString(&path, math.MaxInt) {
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
	if text, ok := allocateText(math.MaxInt); ok || text != nil {
		t.Fatalf("allocateText(MaxInt) returned %d bytes, %v", len(text), ok)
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
		{"/+%", 4, "", "", false, false},
		{"/+%", 5, "\"/+%\"", "/+%25", true, true},
		{"\xff", 2, "", "", false, false},
		{"\xff", 3, "", "%FF", false, true},
		{"\xff", 6, "\"\\xff\"", "%FF", true, true},
	} {
		if text, ok := boundedQuote(test.raw, test.limit); text != test.quote || ok != test.quoteOK {
			t.Errorf("boundedQuote(%q, %d) = %q, %v", test.raw, test.limit, text, ok)
		}
		if text, ok := boundedASCII(test.raw, test.limit); text != test.ascii || ok != test.asciiOK {
			t.Errorf("boundedASCII(%q, %d) = %q, %v", test.raw, test.limit, text, ok)
		}
	}
}
