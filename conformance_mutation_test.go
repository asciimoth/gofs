package gofs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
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
		profile := fullProfile
		profile.Rename = false // Keep the changed observation at one path.
		probe := &control{name: tc.name}
		gofs.RunConformance(probe, profile, func(*control) gofs.FS {
			mode := gofs.OptionalMode{Set: known, Value: perm}
			return reportedMode{gofs.ConformanceMemory(true), gofs.MustPath(tc.path), mode}
		})
		valid := !known || perm&^tc.perm == 0
		if tc.exact {
			valid = known && perm == tc.perm
		}
		if valid {
			if len(probe.diagnostics) > 0 {
				t.Fatal(probe.diagnostics)
			}
		} else if len(probe.diagnostics) != 1 || !strings.Contains(probe.diagnostics[0], tc.diagnostic) {
			t.Fatalf("%s mode %o (known %t): diagnostics = %q, want %q", tc.path, perm, known, probe.diagnostics, tc.diagnostic)
		}
	})
}
