package gofs_test

import (
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"testing"

	"github.com/asciimoth/gofs"
)

type textValue interface {
	gofs.Path | gofs.Name
	ASCII() (string, error)
	Display() (string, error)
	MarshalText() ([]byte, error)
}

func checkText[T interface {
	comparable
	String() string
	ASCII() (string, error)
}](t *testing.T, v T) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var spelling string
	if err := json.Unmarshal(raw, &spelling); err != nil || spelling != formatText(t, v.ASCII) {
		t.Fatalf("JSON spelling = %s, %v", raw, err)
	}
	var decoded T
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded != v {
		t.Fatalf("JSON round trip of %q via %s = %q, %v", v, raw, decoded, err)
	}
}

func checkZeroText[T textValue](t *testing.T, v T, want error) {
	t.Helper()
	for _, render := range []func() (string, error){v.Display, v.ASCII} {
		if text, err := render(); text != "" || !errors.Is(err, want) {
			t.Fatalf("render zero %T = %q, %v", v, text, err)
		}
	}
	if text, err := v.MarshalText(); text != nil || !errors.Is(err, want) {
		t.Fatalf("marshal zero %T = %q, %v", v, text, err)
	}
	if _, err := json.Marshal(v); !errors.Is(err, want) {
		t.Fatalf("JSON zero %T = %v", v, err)
	}
}

func TestTextValidation(t *testing.T) {
	checkZeroText(t, gofs.Name{}, gofs.ErrInvalidName)
	checkZeroText(t, gofs.Path{}, gofs.ErrInvalidPath)
	n := gofs.MustName("keep")
	p := gofs.MustPath("/keep")
	for _, bad := range []string{"", ".", "..", "a/b", "%", "%00", "%2F", "%ff", "a b", "雪", "%41"} {
		if err := n.UnmarshalText([]byte(bad)); !errors.Is(err, gofs.ErrInvalidName) || n.String() != "keep" {
			t.Fatalf("name %q = %q, %v", bad, n, err)
		}
	}
	for _, bad := range []string{"", "a", "//", "/a/", "/.", "/..", "/%", "/%00", "/a%2Fb", "/%ff", "/a b", "/雪", "/%41"} {
		if err := p.UnmarshalText([]byte(bad)); !errors.Is(err, gofs.ErrInvalidPath) || p.String() != "/keep" {
			t.Fatalf("path %q = %q, %v", bad, p, err)
		}
	}
}

func TestNilTextReceivers(t *testing.T) {
	var n *gofs.Name
	var p *gofs.Path
	var target *gofs.LinkTarget
	for _, tc := range []struct {
		decode func([]byte) error
		input  string
		want   error
	}{
		{n.UnmarshalText, "a", gofs.ErrInvalidName},
		{n.UnmarshalJSON, `"a"`, gofs.ErrInvalidName},
		{p.UnmarshalText, "/a", gofs.ErrInvalidPath},
		{p.UnmarshalJSON, `"/a"`, gofs.ErrInvalidPath},
		{target.UnmarshalText, "", gofs.ErrInvalidLink},
		{target.UnmarshalJSON, `"a"`, gofs.ErrInvalidLink},
	} {
		if err := tc.decode([]byte(tc.input)); !errors.Is(err, tc.want) {
			t.Errorf("nil receiver decoding %q returned %v, want %v", tc.input, err, tc.want)
		}
	}
}

func TestJSONNameAndPath(t *testing.T) {
	p, n := gofs.MustPath("/previous"), gofs.MustName("previous")
	for _, raw := range []string{`null`, `""`, `{}`, `[]`, `false`, `123`, `"%FF%2F"`, `"%ff"`} {
		if err := json.Unmarshal([]byte(raw), &p); !errors.Is(err, gofs.ErrInvalidPath) || p.String() != "/previous" {
			t.Errorf("path after %s = %q, %v", raw, p, err)
		}
		if err := json.Unmarshal([]byte(raw), &n); !errors.Is(err, gofs.ErrInvalidName) || n.String() != "previous" {
			t.Errorf("name after %s = %q, %v", raw, n, err)
		}
	}
	if err := json.Unmarshal([]byte(`"/a%2Fb"`), &p); !errors.Is(err, gofs.ErrInvalidPath) || p.String() != "/previous" {
		t.Fatalf("encoded slash = %q, %v", p, err)
	}
	if err := json.Unmarshal([]byte(`"\u002f%FF"`), &p); err != nil || p.String() != "/\xff" {
		t.Fatalf("escaped JSON string = %q, %v", p, err)
	}
	optional := struct {
		Path *gofs.Path
		Name *gofs.Name
	}{&p, &n}
	if err := json.Unmarshal([]byte(`{"Path":null,"Name":null}`), &optional); err != nil || optional.Path != nil || optional.Name != nil {
		t.Fatalf("optional fields = %+v, %v", optional, err)
	}
}

func TestTextMapAndEntry(t *testing.T) {
	path := gofs.MustPath("/a/\xff")
	name := gofs.MustName("%FF")
	input := map[gofs.Path]gofs.Entry{path: {Name: name, Info: gofs.Info{Kind: gofs.KindFile}}}
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var output map[gofs.Path]gofs.Entry
	if err := json.Unmarshal(data, &output); err != nil || len(output) != 1 || output[path] != input[path] {
		t.Fatalf("round trip via %s = %v, %v", data, output, err)
	}
}

func TestLinkTargetText(t *testing.T) {
	keys := make(map[gofs.LinkTarget]gofs.LinkTarget)
	for raw, want := range map[string]string{
		"": "", ".././a/": ".././a/", "/a//b": "/a//b",
		"\xff": "%FF", "%FF": "%25FF", "\x00": "%00", "雪": "%E9%9B%AA",
	} {
		target := gofs.NewLinkTarget(raw)
		text, err := target.MarshalText()
		if err != nil || string(text) != want || target.String() != raw {
			t.Fatalf("target %q = %q, %v", raw, text, err)
		}
		var decoded gofs.LinkTarget
		if err := decoded.UnmarshalText(text); err != nil {
			t.Fatal(err)
		}
		clear(text)
		if decoded != target || decoded.String() != raw {
			t.Fatalf("target %q decoded as %q", raw, decoded)
		}
		keys[target] = target
	}
	data, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[gofs.LinkTarget]gofs.LinkTarget
	if err := json.Unmarshal(data, &decoded); err != nil || !maps.Equal(keys, decoded) {
		t.Fatalf("target keys via %s = %v, %v", data, decoded, err)
	}
	target := gofs.NewLinkTarget("keep")
	for _, invalid := range []string{`null`, `123`, `"%2F"`, `"%ff"`, `"%41"`, `"雪"`, `"%"`} {
		if err := json.Unmarshal([]byte(invalid), &target); !errors.Is(err, gofs.ErrInvalidLink) || target.String() != "keep" {
			t.Errorf("target after %s = %q, %v", invalid, target, err)
		}
	}
}

func TestTextAllBytes(t *testing.T) {
	// Link targets admit even NUL and slash, so exercise the entire table.
	raw := make([]byte, 256)
	for i := range raw {
		raw[i] = byte(i)
	}
	target := gofs.NewLinkTarget(string(raw))
	text, err := target.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	checkASCII(t, target.String(), string(text))
	var decoded gofs.LinkTarget
	if err := decoded.UnmarshalText(text); err != nil {
		t.Fatal(err)
	}
	clear(text)
	if decoded != target {
		t.Fatal("escaped bytes changed after decoding")
	}
	checkText(t, target)
}

func TestTextOwnership(t *testing.T) {
	p := gofs.MustPath("/one")
	n := gofs.MustName("one")
	pathText, err := p.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	nameText, err := n.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	var decodedPath gofs.Path
	var decodedName gofs.Name
	if err := decodedPath.UnmarshalText(pathText); err != nil {
		t.Fatal(err)
	}
	if err := decodedName.UnmarshalText(nameText); err != nil {
		t.Fatal(err)
	}
	pathText[1], nameText[0] = 'x', 'y'
	if decodedPath != p || p.String() != "/one" || decodedName != n || n.String() != "one" {
		t.Fatal("text codecs retained mutable storage")
	}
}

func FuzzTextDecoding(f *testing.F) {
	for _, spelling := range []string{"", "/", "é", "%FF", "/%25FF", "/a%2Fb", "/a/b", "%2e", "%", "%00", "%@0", "%0@"} {
		f.Add(spelling)
	}
	f.Fuzz(func(t *testing.T, spelling string) {
		text := []byte(spelling)
		// Compare both acceptance and decoded bytes against the standard
		// unescaper followed by the public canonical encoder.
		raw, unescapeErr := url.PathUnescape(spelling)
		want := gofs.NewLinkTarget(raw)
		valid := unescapeErr == nil && formatText(t, want.ASCII) == spelling
		target := gofs.NewLinkTarget("keep")
		err := target.UnmarshalText(text)
		if valid {
			if err != nil || target != want {
				t.Fatalf("canonical target %q decoded as %q, %v", spelling, target, err)
			}
		} else if !errors.Is(err, gofs.ErrInvalidLink) || target.String() != "keep" {
			t.Fatalf("invalid target %q decoded as %q, %v", spelling, target, err)
		}
		p := gofs.Root()
		pathErr := p.UnmarshalText(text)
		if parsed, err := gofs.ParsePath(raw); valid && err == nil {
			if pathErr != nil || p != parsed {
				t.Fatalf("canonical path %q decoded as %q, %v", spelling, p, pathErr)
			}
		} else if !errors.Is(pathErr, gofs.ErrInvalidPath) || p != gofs.Root() {
			t.Fatalf("invalid path %q decoded as %q, %v", spelling, p, pathErr)
		}
		n := gofs.MustName("keep")
		nameErr := n.UnmarshalText(text)
		if parsed, err := gofs.ParseName(raw); valid && err == nil {
			if nameErr != nil || n != parsed {
				t.Fatalf("canonical name %q decoded as %q, %v", spelling, n, nameErr)
			}
		} else if !errors.Is(nameErr, gofs.ErrInvalidName) || n.String() != "keep" {
			t.Fatalf("invalid name %q decoded as %q, %v", spelling, n, nameErr)
		}
	})
}

// Compare the direct JSON method, including malformed input that json.Unmarshal
// would reject before dispatch, with the standard JSON string decoder.
func FuzzJSONTextDecoding(f *testing.F) {
	for _, raw := range []string{
		"", `"`, `""`, `null`, `"/x%FF"`, `"a""b"`, `"a\b"`, ` "\u002f%FF" `, `"%2F"`, "\"a\x00b\"",
		`a"`, `"a`, `!a"`, `"a!`, `"/abc`, `"\u002f"`, `"a\u0025FF"`,
		`"%FF%"`, `"/%FF%0"`, `"\u0025FF"`, `"/%GG"`, "\"a\\t\xff\"",
	} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var text *string
		var want gofs.LinkTarget
		valid := json.Unmarshal([]byte(raw), &text) == nil && text != nil && want.UnmarshalText([]byte(*text)) == nil
		got := gofs.NewLinkTarget("keep")
		data := []byte(raw)
		err := got.UnmarshalJSON(data)
		n, p := gofs.MustName("keep"), gofs.MustPath("/keep")
		nameErr := n.UnmarshalJSON(data)
		pathErr := p.UnmarshalJSON(data)
		clear(data)
		if valid {
			if err != nil || got != want {
				t.Fatalf("JSON %q decoded as %q, %v, want %q", raw, got, err, want)
			}
		} else if !errors.Is(err, gofs.ErrInvalidLink) || got.String() != "keep" {
			t.Fatalf("invalid JSON target %q decoded as %q, %v", raw, got, err)
		}
		if name, err := gofs.ParseName(want.String()); valid && err == nil {
			if nameErr != nil || n != name {
				t.Fatalf("JSON %q decoded as %q, %v, want %q", raw, n, nameErr, name)
			}
		} else if !errors.Is(nameErr, gofs.ErrInvalidName) || n.String() != "keep" {
			t.Fatalf("invalid JSON name %q decoded as %q, %v", raw, n, nameErr)
		}
		if path, err := gofs.ParsePath(want.String()); valid && err == nil {
			if pathErr != nil || p != path {
				t.Fatalf("JSON %q decoded as %q, %v, want %q", raw, p, pathErr, path)
			}
		} else if !errors.Is(pathErr, gofs.ErrInvalidPath) || p.String() != "/keep" {
			t.Fatalf("invalid JSON path %q decoded as %q, %v", raw, p, pathErr)
		}
	})
}
