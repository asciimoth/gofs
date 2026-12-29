package gofs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

// Vary the reported permissions without changing the fixture's ability to
// perform later operations. A successful Chmod requires an observable mode.
// Creation can leave the mode unknown or be restricted by a backend umask.
type reportedMode struct {
	gofs.FS
	path gofs.Path
	mode gofs.OptionalMode
}

func (v reportedMode) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if err == nil && p == v.path {
		info.ModeKnown = v.mode.Set
		info.Mode = info.Mode&^0777 | v.mode.Value
	}
	return info, err
}

func FuzzConformanceModes(f *testing.F) {
	cases := []struct {
		name, path, diagnostic string
		perm                   gofs.Mode
		exact                  bool
	}{
		{"namespace", "/dir/private", "private directory permissions", 0700, false},
		{"namespace", "/dir/private/child", "private file permissions", 0700, false},
		{"namespace", "/empty/zero", "explicit mode zero", 0, false},
		{"metadata", "/file", "Chmod:", 0400, true},
		{"links", "/link", "link mode after Chmod", 0500, true},
	}
	for i, tc := range cases {
		f.Add(byte(i), uint16(tc.perm), false)
		for _, perm := range []gofs.Mode{0, tc.perm, tc.perm + 1, 0777} {
			f.Add(byte(i), uint16(perm), true)
		}
	}
	f.Fuzz(func(t *testing.T, index byte, bits uint16, known bool) {
		tc := cases[int(index)%len(cases)]
		perm := gofs.Mode(bits).Perm()
		profile := testfs.FullProfile
		profile.Rename = false // Keep the changed observation at one path.
		probe := &testfs.Control{Name: tc.name}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			mode := gofs.OptionalMode{Set: known, Value: perm}
			return reportedMode{testfs.ConformanceMemory(mem.NewMemory(), true), gofs.MustPath(tc.path), mode}
		})
		valid := !known || perm&^tc.perm == 0
		if tc.exact {
			valid = known && perm == tc.perm
		}
		if valid {
			if len(probe.Diagnostics) > 0 {
				t.Fatal(probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.diagnostic) {
			t.Fatalf("%s mode %o (known %t): diagnostics = %q, want %q", tc.path, perm, known, probe.Diagnostics, tc.diagnostic)
		}
	})
}

// Refuse link creation after staging a sibling. Only the faulty variant
// leaves that sibling behind, without changing the requested name.
type refusedLink struct {
	gofs.FS
	leak bool
}

func (v refusedLink) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, _ gofs.SymlinkOptions) error {
	if strings.HasPrefix(target.String(), "/") {
		return gofs.ErrInvalidLink
	}
	if v.leak && p.Parent() == gofs.MustPath("/empty") {
		if err := v.Mkdir(ctx, gofs.MustPath("/empty/staged"), gofs.CreateSecurity{}); err != nil {
			return err
		}
	}
	return gofs.ErrPermission
}

func TestConformanceLinkRefusal(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, RelativeLinksOnly: true, SymlinkPermissionDenied: true}
	for _, leak := range []bool{false, true} {
		probe := &testfs.Control{Name: "links"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return refusedLink{testfs.ConformanceMemory(mem.NewMemory(), false), leak}
		})
		if leak {
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "empty") {
				t.Fatalf("missed leftover stage: %v", probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 0 {
			t.Fatal(probe.Diagnostics)
		}
	}
}

func TestConformanceFilePolicyRefusal(t *testing.T) {
	// Memory accepts both policies. A profile claiming it refuses either
	// must fail even when directory creation is outside the workload.
	for _, profile := range []gofs.ConformanceProfile{
		{Writable: true, NoOwnerOnly: true},
		{Writable: true, NoExplicitMode: true},
	} {
		probe := &testfs.Control{Name: "namespace"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return testfs.ConformanceMemory(mem.NewMemory(), false)
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "unsupported file creation policy") {
			t.Fatalf("profile %+v: %v", profile, probe.Diagnostics)
		}
	}
}

// A successful publication can still leak a sibling. Check the parent
// even when the new link and its target are correct.
type leakingLink struct{ gofs.FS }

func (v leakingLink) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, opts gofs.SymlinkOptions) error {
	if err := v.FS.CreateSymlink(ctx, p, target, opts); err != nil {
		return err
	}
	return v.Mkdir(ctx, gofs.MustPath("/dir/staged"), gofs.CreateSecurity{})
}

func TestConformanceLinkPublication(t *testing.T) {
	probe := &testfs.Control{Name: "links"}
	gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
		return leakingLink{testfs.ConformanceMemory(mem.NewMemory(), true)}
	})
	if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "staged") {
		t.Fatalf("missed leftover stage: %v", probe.Diagnostics)
	}
}

type changedListing struct {
	gofs.FS
	change func([]gofs.Entry) ([]gofs.Entry, error)
}

func (v changedListing) OpenDir(ctx context.Context, p gofs.Path) (gofs.Dir, error) {
	d, err := v.FS.OpenDir(ctx, p)
	if err != nil {
		return nil, err
	}
	return faultyDir{d, func(_ int, batch []gofs.Entry, err error) ([]gofs.Entry, error) {
		if err != nil {
			return batch, err
		}
		return v.change(batch)
	}}, nil
}

// The fixture starts without links. A backend might expose the type of
// its staging file in the listing, or in both metadata calls, even though
// Readlink already sees the published target.
func TestConformanceCreatedLinkKind(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, CreateSymlink: true}
	for _, staleLookup := range []bool{false, true} {
		probe := &testfs.Control{Name: "links"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			v := changedListing{testfs.ConformanceMemory(mem.NewMemory(), false), func(batch []gofs.Entry) ([]gofs.Entry, error) {
				for i := range batch {
					if batch[i].Info.IsSymlink() {
						batch[i].Info.Kind = gofs.KindFile
					}
				}
				return batch, nil
			}}
			if !staleLookup {
				return v
			}
			return faultyStat{v, func(info gofs.Info, err error) (gofs.Info, error) {
				if info.IsSymlink() {
					info.Kind = gofs.KindFile
				}
				return info, err
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "kind") {
			t.Fatalf("stale lookup %t: %v", staleLookup, probe.Diagnostics)
		}
	}
}

func TestConformanceLinkSiblingMetadata(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, CreateSymlink: true, KnownSize: true}
	for _, tc := range []struct {
		want   string
		change func(*gofs.Info)
	}{
		{"size", func(info *gofs.Info) { info.SizeKnown = false }},
		{"mount protection", func(info *gofs.Info) { info.MountProtected = true }},
	} {
		probe := &testfs.Control{Name: "links"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return changedListing{testfs.ConformanceMemory(mem.NewMemory(), false), func(batch []gofs.Entry) ([]gofs.Entry, error) {
				for i := range batch {
					if batch[i].Name.String() == "inner" {
						tc.change(&batch[i].Info)
					}
				}
				return batch, nil
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Errorf("expected %q diagnostic, got %v", tc.want, probe.Diagnostics)
		}
	}
}

// A correct lookup cannot compensate for a broken listing. In particular
// a short listing can have the right metadata for every returned child.
func TestConformanceLinkListing(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, CreateSymlink: true}
	for _, tc := range []struct {
		want   string
		change func([]gofs.Entry) ([]gofs.Entry, error)
	}{
		{"should contain", func(b []gofs.Entry) ([]gofs.Entry, error) { return b[:1], nil }},
		{"repeated child", func(b []gofs.Entry) ([]gofs.Entry, error) { return []gofs.Entry{b[0], b[0]}, nil }},
		{"ReadDir", func(b []gofs.Entry) ([]gofs.Entry, error) { return b, gofs.ErrPermission }},
	} {
		probe := &testfs.Control{Name: "links"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return changedListing{testfs.ConformanceMemory(mem.NewMemory(), false), func(b []gofs.Entry) ([]gofs.Entry, error) {
				if len(b) == 2 {
					return tc.change(b)
				}
				return b, nil
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Fatalf("wanted %q, got %v", tc.want, probe.Diagnostics)
		}
	}
}

// A refused directory replacement must preserve the source's metadata
// even when both listings and the child's bytes still look correct.
type refusedDirectoryReplace struct {
	gofs.FS
	changeMode bool
}

func (v refusedDirectoryReplace) Rename(ctx context.Context, from, to gofs.Path, opts gofs.RenameOptions) error {
	if opts.Replace && from == gofs.MustPath("/dir") && to == gofs.MustPath("/empty") {
		if v.changeMode {
			if err := v.Chmod(ctx, from, 0500); err != nil {
				return err
			}
		}
		return gofs.ErrNotSupported
	}
	return v.FS.Rename(ctx, from, to, opts)
}

func TestConformanceDirectoryReplacementRefusal(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, Rename: true, NoDirectoryReplace: true}
	for _, change := range []bool{false, true} {
		probe := &testfs.Control{Name: "rename"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return refusedDirectoryReplace{testfs.ConformanceMemory(mem.NewMemory(), false), change}
		})
		if change {
			if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "mode changed") {
				t.Fatalf("missed changed source: %v", probe.Diagnostics)
			}
		} else if len(probe.Diagnostics) != 0 {
			t.Fatal(probe.Diagnostics)
		}
	}
}

// A sharing refusal must leave the writer attached to the named file.
// A writer attached to a different object is invisible to a read-only
// check of the original contents after close.
type blockedRemoval struct {
	gofs.FS
	detach bool
	writer gofs.File
	code   error
	effect gofs.Effect
}

func (v *blockedRemoval) Open(ctx context.Context, p gofs.Path, opts gofs.OpenOptions) (gofs.File, error) {
	if !opts.Write || p != gofs.MustPath("/dir/inner") {
		return v.FS.Open(ctx, p, opts)
	}
	if v.detach {
		p = gofs.MustPath("/file")
	}
	f, err := v.FS.Open(ctx, p, opts)
	v.writer = f
	return f, err
}

func (v *blockedRemoval) Remove(ctx context.Context, p gofs.Path) error {
	if v.writer != nil && p == gofs.MustPath("/dir/inner") {
		if _, err := v.writer.Write(nil); err == nil {
			return &gofs.OpError{Op: "Remove", Path: p, Stage: "sharing", Code: v.code, Effect: v.effect}
		}
	}
	return v.FS.Remove(ctx, p)
}

func TestConformanceBlockedRemoval(t *testing.T) {
	profile := gofs.ConformanceProfile{Writable: true, Mkdir: true, Remove: true, NoOpenRemove: true}
	for _, tc := range []struct {
		detach bool
		code   error
		effect gofs.Effect
		want   string
	}{
		{false, nil, gofs.EffectNone, ""},
		{true, nil, gofs.EffectNone, "inside"},
		{false, gofs.ErrPermission, gofs.EffectNone, "remove open file"},
		{false, nil, gofs.EffectUnknown, "remove open file"},
		{false, nil, gofs.EffectApplied, "remove open file"},
	} {
		probe := &testfs.Control{Name: "namespace"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return &blockedRemoval{FS: testfs.ConformanceMemory(mem.NewMemory(), false), detach: tc.detach, code: tc.code, effect: tc.effect}
		})
		if tc.want == "" && len(probe.Diagnostics) == 0 {
			continue
		}
		if tc.want == "" || len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Fatalf("case %+v: %v", tc, probe.Diagnostics)
		}
	}
}

// Model a backend that cannot honor either creation policy. Existing
// files still open, and an occupied slot takes precedence for Exclusive.
type limitedCreation struct {
	gofs.FS
	exclusive    bool
	linkPolicies map[gofs.CreateSecurity]bool
}

func (v limitedCreation) Open(ctx context.Context, p gofs.Path, o gofs.OpenOptions) (gofs.File, error) {
	if o.Exclusive && !v.exclusive || p.IsRoot() && o.Coherent {
		return nil, gofs.ErrNotSupported
	}
	if o.Create && !o.Security.Equal(gofs.CreateSecurity{}) {
		if _, err := v.Lstat(ctx, p); err != nil {
			return nil, gofs.ErrNotSupported
		}
	}
	return v.FS.Open(ctx, p, o)
}

func (v limitedCreation) Mkdir(ctx context.Context, p gofs.Path, s gofs.CreateSecurity) error {
	if !s.Equal(gofs.CreateSecurity{}) {
		return gofs.ErrNotSupported
	}
	return v.FS.Mkdir(ctx, p, s)
}

func (v limitedCreation) CreateSymlink(ctx context.Context, p gofs.Path, target gofs.LinkTarget, o gofs.SymlinkOptions) error {
	if !o.Security.Equal(gofs.CreateSecurity{}) {
		v.linkPolicies[o.Security] = true
		return gofs.ErrNotSupported
	}
	if strings.HasPrefix(target.String(), "/") {
		return gofs.ErrInvalidLink
	}
	return v.FS.CreateSymlink(ctx, p, target, o)
}

func TestConformanceLimitedCreation(t *testing.T) {
	for _, exclusive := range []bool{false, true} {
		profile := gofs.ConformanceProfile{
			Writable: true, Exclusive: exclusive, Mkdir: true, Remove: true, CreateSymlink: true,
			NoOwnerOnly: true, NoExplicitMode: true, RelativeLinksOnly: true,
		}
		policies := make(map[gofs.CreateSecurity]bool)
		for _, name := range []string{"namespace", "links", "lookup"} {
			probe := &testfs.Control{Name: name}
			gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
				return limitedCreation{testfs.ConformanceMemory(mem.NewMemory(), false), exclusive, policies}
			})
			if name == "lookup" {
				if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "coherent open at root") {
					t.Fatalf("missed wrong root precedence: %v", probe.Diagnostics)
				}
			} else if len(probe.Diagnostics) != 0 {
				t.Fatalf("%s, exclusive %t: %v", name, exclusive, probe.Diagnostics)
			}
		}
		for _, policy := range []gofs.CreateSecurity{{Access: gofs.OwnerOnly}, {Perm: gofs.WithMode(0)}} {
			if !policies[policy] {
				t.Errorf("missing link creation check for %+v", policy)
			}
		}
	}
}
