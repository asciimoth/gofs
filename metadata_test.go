package gofs_test

import (
	"io/fs"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
)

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
		{gofs.CreateSecurity{Owner: gofs.OptionalPrincipal{Set: true}}, gofs.ErrInvalidOptions},
		{gofs.CreateSecurity{Group: gofs.OptionalPrincipal{Set: true}}, gofs.ErrInvalidOptions},
	} {
		if got := tc.security.Validate(); got != tc.want {
			t.Errorf("Validate(%+v) = %v, want %v", tc.security, got, tc.want)
		}
	}
}

func FuzzCreateSecurity(f *testing.F) {
	f.Add(byte(0), uint32(0777), byte(7), "local", "unix-uid", "0")
	f.Add(byte(1), uint32(1), byte(1), "", "", "")
	f.Add(byte(2), uint32(0), byte(8), "", "", "")
	f.Add(byte(1), uint32(0), byte(12), "", "", "")
	f.Fuzz(func(t *testing.T, access byte, bits uint32, fields byte, authority, scheme, id string) {
		p := gofs.PrincipalID{Authority: authority, Scheme: scheme, ID: id}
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
