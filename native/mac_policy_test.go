package native

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
)

func TestDarwinPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{"", gofs.ErrInvalidName}, {"a\xff", gofs.ErrInvalidName},
		{"..namedfork", nil}, {"é", nil},
		{strings.Repeat("a", 1023), nil},
		{strings.Repeat("é", 512), gofs.ErrNameTooLong},
	} {
		if err := darwinName(tc.name); err != tc.want {
			t.Errorf("name %q gave %v, want %v", tc.name, err, tc.want)
		}
	}
	for _, pair := range [][2]string{{"A", "a"}, {"abc", "abc"}, {"e\u0301", "é"}, {"x", "Xé"}, {"é", "b"}} {
		if darwinDistinct(pair[0], pair[1]) {
			t.Errorf("allowed ambiguous pair %q", pair)
		}
	}
	if !darwinDistinct("a1", "A2") {
		t.Fatal("declined distinct names")
	}
	const bit = uint32(1 << 19)
	for _, valid := range []uint32{bit, ^bit} {
		for _, supported := range []uint32{bit, ^bit} {
			if darwinCanExclude(valid, supported) != (valid == bit && supported == bit) {
				t.Errorf("wrong capability result for %#x, %#x", valid, supported)
			}
		}
	}
}

func FuzzDarwinPolicy(f *testing.F) {
	const bit = uint32(1 << 19)
	f.Add("A", "a", bit, ^bit)
	f.Add("file", "other", bit, bit)
	f.Add("e\u0301", "é", ^bit, bit)
	f.Add("\xff", "", uint32(0), uint32(0))
	f.Add(strings.Repeat("a", 1024), "a", ^uint32(0), bit)
	f.Fuzz(func(t *testing.T, a, b string, valid, supported uint32) {
		for _, name := range []string{a, b} {
			var want error
			switch {
			case len(name) > 1023:
				want = gofs.ErrNameTooLong
			case name == "" || !utf8.ValidString(name):
				want = gofs.ErrInvalidName
			}
			if got := darwinName(name); got != want {
				t.Fatalf("name %q gave %v, want %v", name, got, want)
			}
		}
		ascii := func(s string) bool {
			return strings.IndexFunc(s, func(r rune) bool { return r > 127 }) == -1
		}
		want := ascii(a) && ascii(b) && strings.ToLower(a) != strings.ToLower(b)
		if darwinDistinct(a, b) != want || darwinDistinct(b, a) != want {
			t.Fatalf("invalid alias decision for %q and %q", a, b)
		}
		if darwinCanExclude(valid, supported) != (valid&supported&bit == bit) {
			t.Fatalf("invalid exclusion decision for %#x and %#x", valid, supported)
		}
	})
}
