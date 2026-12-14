package gofs_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asciimoth/gofs"
)

func TestInfoKind(t *testing.T) {
	for _, kind := range []gofs.Kind{gofs.KindUnknown, gofs.KindFile, gofs.KindDirectory, gofs.KindSymlink, gofs.KindOther} {
		info := gofs.Info{Kind: kind}
		if info.IsRegular() != (kind == gofs.KindFile) || info.IsDir() != (kind == gofs.KindDirectory) ||
			info.IsSymlink() != (kind == gofs.KindSymlink) {
			t.Errorf("incorrect type checks with unknown mode for kind %d", kind)
		}
	}
}

func TestCopyPermissionBits(t *testing.T) {
	info := gofs.Info{Kind: gofs.KindDirectory, ModeKnown: true, Mode: fs.ModeDir | fs.ModeSticky | 0750}
	policy := gofs.CreateSecurity{Perm: gofs.WithMode(info.Mode)}
	if err := policy.Validate(); err != gofs.ErrInvalidOptions {
		t.Fatalf("full directory mode accepted: %v", err)
	}
	policy.Perm = gofs.WithMode(info.Mode.Perm())
	if err := policy.Validate(); err != nil || policy.Perm != gofs.WithMode(0750) {
		t.Fatalf("copy permissions = %+v, %v", policy.Perm, err)
	}
}

func TestEntryMetadataSnapshot(t *testing.T) {
	entry := gofs.Entry{
		Name: gofs.MustName("empty"),
		Info: gofs.Info{
			Kind: gofs.KindFile, SizeKnown: true, ModeKnown: true,
			Owner: gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{
				Authority: "local", Scheme: "unix-uid", ID: "0",
			}},
		},
	}
	updated := entry
	updated.Info.Size, updated.Info.Mode = 32, 0600
	updated.Info.ModTime, updated.Info.ModTimeKnown = time.Unix(0, 0), true
	updated.Info.Owner.Value.ID = "1"
	updated.Info.Group = gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{
		Authority: "local", Scheme: "unix-gid", ID: "0",
	}}
	if entry.Info.Size != 0 || !entry.Info.SizeKnown || entry.Info.Mode.Perm() != 0 || !entry.Info.ModeKnown ||
		entry.Info.ModTimeKnown || !entry.Info.Owner.Set || entry.Info.Owner.Value.ID != "0" || entry.Info.Group.Set {
		t.Fatalf("copy altered the original metadata: %+v", entry.Info)
	}
}

func TestCreationPolicyConstructors(t *testing.T) {
	id := gofs.PrincipalID{Authority: "local", Scheme: "unix-uid", ID: "0"}
	for _, mode := range []gofs.Mode{0, 0400, 0777} {
		policy := gofs.CreateSecurity{Perm: gofs.WithMode(mode), Owner: gofs.WithPrincipal(id)}
		if err := policy.Validate(); err != nil || !policy.Perm.Set || policy.Perm.Value != mode ||
			!policy.Owner.Set || policy.Owner.Value != id || policy.Group.Set {
			t.Fatalf("policy = %+v, %v", policy, err)
		}
	}
	if gofs.WithMode(0) == (gofs.OptionalMode{}) {
		t.Fatal("mode 0000 must be distinct from an absent mode")
	}
}

func TestCreateSecurity(t *testing.T) {
	principal := gofs.OptionalPrincipal{Set: true, Value: gofs.PrincipalID{
		Authority: "local", Scheme: "unix-gid", ID: "0",
	}}
	for _, tc := range []struct {
		security gofs.CreateSecurity
		want     error
	}{
		{gofs.CreateSecurity{}, nil},
		{gofs.CreateSecurity{Group: principal, Perm: gofs.OptionalMode{Set: true}}, nil},
		{gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.OptionalMode{Set: true, Value: 0700}}, nil},
		{gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: 0777}}, nil},
		{gofs.CreateSecurity{Perm: gofs.OptionalMode{Value: fs.ModeDir}, Owner: gofs.OptionalPrincipal{Value: gofs.PrincipalID{Scheme: "ignored"}}}, nil},
		{gofs.CreateSecurity{Access: 2}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true, Value: fs.ModeSetuid}}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.OptionalMode{Set: true, Value: 0710}}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Owner: gofs.WithPrincipal(gofs.PrincipalID{Scheme: "uid", ID: "1"})}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Group: gofs.WithPrincipal(gofs.PrincipalID{Authority: "local", ID: "1"})}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Owner: gofs.WithPrincipal(gofs.PrincipalID{Authority: "local", Scheme: "uid"})}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Owner: gofs.OptionalPrincipal{Set: true}}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Group: gofs.OptionalPrincipal{Set: true}}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Group: gofs.WithPrincipal(gofs.PrincipalID{})}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.WithMode(0644)}, gofs.ErrInvalidOptions},
	} {
		if got := tc.security.Validate(); got != tc.want {
			t.Errorf("Validate(%+v) = %v, want %v", tc.security, got, tc.want)
		}
	}
}

func TestPrincipalJSON(t *testing.T) {
	p := gofs.PrincipalID{Authority: "local", Scheme: "user", ID: "a%FF\uFFFD"}
	data, err := json.Marshal(p)
	if err != nil || string(data) != `{"Authority":"local","Scheme":"user","ID":"a%FF�"}` {
		t.Fatalf("principal JSON = %s, %v", data, err)
	}
	for _, field := range []*string{&p.Authority, &p.Scheme, &p.ID} {
		old := *field
		*field = "\xff"
		policy := gofs.CreateSecurity{Owner: gofs.WithPrincipal(p)}
		if err := policy.Validate(); err != nil {
			t.Fatal(err)
		}
		for _, value := range []any{p, policy, gofs.Info{Group: policy.Owner}} {
			if data, err := json.Marshal(value); data != nil || !errors.Is(err, gofs.ErrInvalidOptions) {
				t.Fatalf("lossy JSON for %T = %s, %v", value, data, err)
			}
		}
		*field = old
	}
}

func TestPrincipalJSONDecoding(t *testing.T) {
	before := gofs.PrincipalID{Authority: "host", Scheme: "user", ID: "keep"}
	for _, tc := range []struct{ raw, id string }{
		{`{"ID":"\uD83D\ude03"}`, "😃"},
		{`{"id":"�\ufffd"}`, "��"},
		{`{"ID":"\\ud800\/\\udc00"}`, `\ud800/\udc00`},
		{`{"ID":"\ud7ff\ue000"}`, "\ud7ff\ue000"},
		{`{"ID":null}`, "keep"},
	} {
		got, want := before, before
		want.ID = tc.id
		if err := json.Unmarshal([]byte(tc.raw), &got); err != nil || got != want {
			t.Errorf("decode %s = %+v, %v, want %+v", tc.raw, got, err, want)
		}
	}
	for _, raw := range []string{
		`{"Authority":"` + "\xff" + `"}`,
		`{"Scheme":"\udc00"}`,
		`{"Authority":"changed","ID":"\ud800"}`,
		`{"ID":"\ud800\ud800"}`,
		`{"ID":"\ud800x\udc00"}`,
		`{"ID":"\ud800auDC00"}`,
		`{"ID":"\ud800\nDC00"}`,
		`{"ID":"\n\ud800"}`,
		`{"ID":"\ud800\udc00\ud800"}`,
		`{"ID":"\ud800","ID":"valid"}`,
	} {
		got := before
		if err := json.Unmarshal([]byte(raw), &got); !errors.Is(err, gofs.ErrInvalidOptions) || got != before {
			t.Errorf("decode %q = %+v, %v, want unchanged principal and ErrInvalidOptions", raw, got, err)
		}
		optional := gofs.WithPrincipal(before)
		data := []byte(`{"Set":false,"Value":` + raw + `}`)
		if err := json.Unmarshal(data, &optional); !errors.Is(err, gofs.ErrInvalidOptions) || optional != gofs.WithPrincipal(before) {
			t.Errorf("decode %q = %+v, %v, want unchanged optional principal and ErrInvalidOptions", data, optional, err)
		}
	}
}

func TestNilMetadataReceivers(t *testing.T) {
	for _, dst := range []json.Unmarshaler{(*gofs.PrincipalID)(nil), (*gofs.OptionalPrincipal)(nil), (*gofs.OptionalMode)(nil)} {
		if err := dst.UnmarshalJSON([]byte(`{}`)); err != gofs.ErrInvalidOptions {
			t.Errorf("nil %T returned %v", dst, err)
		}
	}
}

func TestPrincipalJSONTypeFailure(t *testing.T) {
	checkPrincipalUpdate(t, []byte(`{"Scheme":"changed","ID":42}`))
}

func FuzzPrincipalUpdate(f *testing.F) {
	for _, raw := range []string{
		`{}`, `{"ID":"a\\b"}`, `{"Scheme":"changed","ID":42}`,
		`{"ID":"\ud800"}`, `{"ID":"` + "\xff" + `"}`, `{"ID":"\ud83d\ude03"}`, `{`,
	} {
		f.Add([]byte(raw))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		checkPrincipalUpdate(t, raw)
	})
}

// A failed nested update must roll back the presence flag as well as
// every field decoded before the error.
func checkPrincipalUpdate(t *testing.T, raw []byte) {
	t.Helper()
	before := gofs.PrincipalID{Authority: "old", Scheme: "user", ID: "keep"}
	type plain gofs.PrincipalID
	expected := plain(before)
	decodeErr := json.Unmarshal(raw, &expected)
	got := before
	err := got.UnmarshalJSON(raw)
	if err == nil {
		if decodeErr != nil || !utf8.Valid(raw) || got != gofs.PrincipalID(expected) {
			t.Fatalf("principal update %q = %+v, want %+v, %v", raw, got, expected, decodeErr)
		}
	} else if got != before || decodeErr == nil && !errors.Is(err, gofs.ErrInvalidOptions) {
		t.Fatalf("failed update %q = %+v, %v", raw, got, err)
	}
	data := append([]byte(`{"Set":false,"Value":`), raw...)
	data = append(data, '}')
	if !json.Valid(raw) || !json.Valid(data) {
		return
	}
	optional := gofs.WithPrincipal(before)
	nestedErr := optional.UnmarshalJSON(data)
	want := gofs.OptionalPrincipal{Set: err != nil, Value: got}
	if (nestedErr == nil) != (err == nil) || optional != want {
		t.Fatalf("nested update %q = %+v, %v, want %+v (principal error %v)", raw, optional, nestedErr, want, err)
	}
}

func TestOptionalModeJSONDecoding(t *testing.T) {
	before := gofs.OptionalMode{Value: 0777}
	for _, raw := range []string{
		`{"Set":true,"Value":-1}`,
		`{"Value":0,"Set":"yes"}`,
		`{"Set":true,"Value":4294967296}`,
	} {
		got := before
		if err := json.Unmarshal([]byte(raw), &got); err == nil || got != before {
			t.Errorf("decode %s = %+v, %v, want unchanged mode and an error", raw, got, err)
		}
	}
	got := gofs.WithMode(0600)
	if err := json.Unmarshal([]byte(`{"Value":0}`), &got); err != nil || got != gofs.WithMode(0) {
		t.Fatalf("update to mode 0000 = %+v, %v", got, err)
	}
}

func TestAbsentPolicyJSON(t *testing.T) {
	policy := gofs.CreateSecurity{
		Perm:  gofs.OptionalMode{Value: 0777},
		Owner: gofs.OptionalPrincipal{Value: gofs.PrincipalID{ID: "\xff"}},
		Group: gofs.OptionalPrincipal{Value: gofs.PrincipalID{ID: "ignored"}},
	}
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := json.Marshal(gofs.CreateSecurity{})
	if err != nil || string(data) != string(zero) {
		t.Fatalf("absent policy = %s, want %s, %v", data, zero, err)
	}
	if data, err := json.Marshal(gofs.WithMode(0)); err != nil || string(data) != `{"Set":true,"Value":0}` {
		t.Fatalf("explicit mode 0000 = %s, %v", data, err)
	}
}

func FuzzCreateSecurity(f *testing.F) {
	f.Add(byte(0), uint32(0), byte(2), "local", "user", "\xff")
	f.Add(byte(0), uint32(0777), byte(7), "local", "unix-uid", "0")
	f.Add(byte(1), uint32(1), byte(1), "", "", "")
	f.Add(byte(2), uint32(0), byte(8), "", "", "")
	f.Add(byte(1), uint32(0), byte(12), "", "", "")
	f.Fuzz(func(t *testing.T, access byte, bits uint32, fields byte, authority, scheme, id string) {
		p := gofs.PrincipalID{Authority: authority, Scheme: scheme, ID: id}
		data, err := json.Marshal(p)
		validText := utf8.ValidString(authority) && utf8.ValidString(scheme) && utf8.ValidString(id)
		if validText {
			var got gofs.PrincipalID
			if err != nil || json.Unmarshal(data, &got) != nil || got != p {
				t.Fatalf("principal round trip %q -> %s -> %q, %v", p, data, got, err)
			}
		} else if !errors.Is(err, gofs.ErrInvalidOptions) {
			t.Fatalf("invalid UTF-8 principal = %s, %v", data, err)
		}
		s := gofs.CreateSecurity{
			Access: gofs.CreateAccess(access),
			Perm:   gofs.OptionalMode{Set: fields&1 != 0, Value: gofs.Mode(bits)},
			Owner:  gofs.OptionalPrincipal{Set: fields&2 != 0, Value: p},
			Group:  gofs.OptionalPrincipal{Set: fields&4 != 0, Value: p},
		}
		normalized := s
		if !s.Perm.Set {
			normalized.Perm.Value = 0
		}
		if !s.Owner.Set {
			normalized.Owner.Value = gofs.PrincipalID{}
		}
		if !s.Group.Set {
			normalized.Group.Value = gofs.PrincipalID{}
		}
		if !normalized.Equal(s) || !s.Equal(normalized) {
			t.Fatal("normalization changed policy")
		}
		encoded, encodeErr := json.Marshal(s)
		if !validText && (s.Owner.Set || s.Group.Set) {
			if !errors.Is(encodeErr, gofs.ErrInvalidOptions) {
				t.Fatalf("encoded malformed principal in policy: %s, %v", encoded, encodeErr)
			}
		} else {
			var decoded gofs.CreateSecurity
			if encodeErr != nil || json.Unmarshal(encoded, &decoded) != nil || decoded != normalized {
				t.Fatalf("policy round trip via %s = %+v, %v, want %+v", encoded, decoded, encodeErr, normalized)
			}
		}
		// Change one principal ID. Only a present field changes the policy.
		other := s
		principal := &other.Owner
		if fields&8 != 0 {
			principal = &other.Group
		}
		principal.Value.ID += "x"
		wantEqual := !principal.Set
		if s.Equal(other) != wantEqual || other.Equal(s) != wantEqual {
			t.Fatalf("Equal(%+v, %+v) disagrees with field presence", s, other)
		}
		valid := access < 2
		if s.Perm.Set {
			valid = valid && bits <= 0777 && (access != 1 || bits%0100 == 0)
		}
		if s.Owner.Set || s.Group.Set {
			valid = valid && authority != "" && scheme != "" && id != ""
		}
		var want error
		if !valid {
			want = gofs.ErrInvalidOptions
		}
		if err := s.Validate(); err != want {
			t.Fatalf("Validate(%+v) = %v, want %v", s, err, want)
		}
	})
}

func TestSecurityEquality(t *testing.T) {
	explicitZero := gofs.CreateSecurity{Perm: gofs.OptionalMode{Set: true}}
	if explicitZero.Equal(gofs.CreateSecurity{}) {
		t.Fatal("explicit mode 0000 and absent mode must differ")
	}

	id := gofs.PrincipalID{Authority: "local", Scheme: "unix-uid", ID: "0"}
	ignored := gofs.CreateSecurity{
		Perm:  gofs.OptionalMode{Value: 0700},
		Owner: gofs.OptionalPrincipal{Value: id},
		Group: gofs.OptionalPrincipal{Value: id},
	}
	if !ignored.Equal(gofs.CreateSecurity{}) {
		t.Fatal("absent payloads must be ignored")
	}
	s := ignored
	s.Perm.Set, s.Owner.Set, s.Group.Set = true, true, true
	for _, change := range []func(*gofs.CreateSecurity){
		func(p *gofs.CreateSecurity) { p.Perm.Set = false },
		func(p *gofs.CreateSecurity) { p.Perm.Value = 0 },
		func(p *gofs.CreateSecurity) { p.Group.Set = false },
		func(p *gofs.CreateSecurity) { p.Owner.Set = false },
		func(p *gofs.CreateSecurity) { p.Owner.Value.Authority = "remote" },
		func(p *gofs.CreateSecurity) { p.Owner.Value.Scheme = "windows-sid" },
		func(p *gofs.CreateSecurity) { p.Group.Value.ID = "1" },
		func(p *gofs.CreateSecurity) { p.Access = gofs.OwnerOnly },
	} {
		other := s
		change(&other)
		if s.Equal(other) || other.Equal(s) || !s.Equal(s) {
			t.Fatalf("equality of %+v and %+v", s, other)
		}
	}
}

// Exercise the full range of UTF-16 code units, including combinations
// that encoding/json would silently replace with one or two U+FFFDs.
func FuzzPrincipalEscapes(f *testing.F) {
	for _, pair := range [][2]uint16{{0, 0xfffd}, {0xd800, 0xdc00}, {0xdbff, 0xdfff}, {0xd800, 0}, {0, 0xdc00}} {
		f.Add(pair[0], pair[1])
	}
	f.Fuzz(func(t *testing.T, a, b uint16) {
		data := []byte(fmt.Sprintf(`{"ID":"\u%04X\u%04x"}`, a, b))
		before := gofs.PrincipalID{ID: "keep"}
		got := before
		err := json.Unmarshal(data, &got)
		isPair := 0xd800 <= a && a <= 0xdbff && 0xdc00 <= b && b <= 0xdfff
		if !isPair && (0xd800 <= a && a <= 0xdfff || 0xd800 <= b && b <= 0xdfff) {
			if !errors.Is(err, gofs.ErrInvalidOptions) || got != before {
				t.Fatalf("invalid escapes %s produced %+v, %v", data, got, err)
			}
			return
		}
		var want struct{ ID string }
		if err != nil || json.Unmarshal(data, &want) != nil || got.ID != want.ID {
			t.Fatalf("valid escapes %s produced %+v, %v, want %q", data, got, err, want.ID)
		}
	})
}
