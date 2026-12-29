package gofs_test

import (
	"context"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

// All handles in the database scenario share the injection point. Corrupt
// just one write, even when the same page is written again during recovery.
type databaseWrite struct {
	gofs.File
	remaining *int
	offset    uint16
	delta     byte
}

func (f databaseWrite) Write(p []byte) (int, error) {
	if *f.remaining == 0 && len(p) > 0 {
		p = append([]byte(nil), p...)
		p[int(f.offset)%len(p)] += f.delta
	}
	*f.remaining--
	return f.File.Write(p)
}

func FuzzConformanceDatabase(f *testing.F) {
	const page = 4096
	stages := []string{
		"database header changed",
		"rollback journal lost the original page",
		"unexpected pages before rollback",
		"unexpected pages before rollback",
		"rollback failed to restore original pages",
		"commit journal lost the original page",
		"unexpected pages after commit",
	}
	for i := range stages {
		f.Add(byte(i), uint16(0), false)
		f.Add(byte(i), uint16(page-1), true)
	}
	f.Add(byte(0), uint16(page), false)
	f.Add(byte(0), uint16(2*page-1), true)
	f.Fuzz(func(t *testing.T, stage byte, offset uint16, decrease bool) {
		index := int(stage) % len(stages)
		want := stages[index]
		if index == 0 && offset%(2*page) >= page {
			want = "wrong page before transaction"
		}
		delta := byte(1)
		if decrease {
			delta = 255
		}
		remaining := index
		fault := conformanceFault{"database", "scenario/database", want, func(file gofs.File) gofs.File {
			return databaseWrite{file, &remaining, offset, delta}
		}}
		fault.check(t)
	})
}

// Refuse the first ref replacement. A successful retry would conceal
// changes made to the old ref during the refusal.
type blockedRef struct {
	gofs.FS
	refused          bool
	changeProtection bool
	code             error
	effect           gofs.Effect
}

func (v *blockedRef) Rename(ctx context.Context, from, to gofs.Path, opts gofs.RenameOptions) error {
	if opts.Replace && !v.refused {
		v.refused = true
		return &gofs.OpError{Op: "Rename", Path: from, NewPath: to, Code: v.code, Effect: v.effect}
	}
	return v.FS.Rename(ctx, from, to, opts)
}

func (v *blockedRef) Lstat(ctx context.Context, p gofs.Path) (gofs.Info, error) {
	info, err := v.FS.Lstat(ctx, p)
	if v.refused && v.changeProtection && p == gofs.MustPath("/.git/refs/heads/main") && err == nil {
		info.MountProtected = true
	}
	return info, err
}

func TestConformanceBlockedRef(t *testing.T) {
	profile := testfs.FullProfile
	profile.NoOpenReplace = true
	for _, tc := range []struct {
		block, change bool
		code          error
		effect        gofs.Effect
		want          string
	}{
		{false, false, nil, gofs.EffectNone, "replace open ref"},
		{true, false, nil, gofs.EffectNone, ""},
		{true, false, gofs.ErrPermission, gofs.EffectNone, ""},
		{true, true, nil, gofs.EffectNone, "mount protection changed"},
		{true, false, gofs.ErrExist, gofs.EffectNone, "replace open ref"},
		{true, false, nil, gofs.EffectUnknown, "replace open ref"},
		{true, false, gofs.ErrPermission, gofs.EffectPartial, "replace open ref"},
	} {
		probe := &testfs.Control{Name: "scenario/git"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			v := testfs.ConformanceMemory(mem.NewMemory(), true)
			if tc.block {
				return &blockedRef{FS: v, changeProtection: tc.change, code: tc.code, effect: tc.effect}
			}
			return v
		})
		if tc.want == "" && len(probe.Diagnostics) == 0 {
			continue
		}
		if tc.want == "" || len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Fatalf("case %+v: %v", tc, probe.Diagnostics)
		}
	}
}

// A mirror can preserve all bytes while losing metadata during publication.
type mirrorMetadata struct {
	gofs.FS
	change func(*gofs.Info)
}

func (v mirrorMetadata) Sub(ctx context.Context, p gofs.Path) (gofs.FS, error) {
	sub, err := v.FS.Sub(ctx, p)
	if err != nil || p != gofs.MustPath("/empty") {
		return sub, err
	}
	return faultyStat{sub, func(info gofs.Info, err error) (gofs.Info, error) {
		if err == nil {
			v.change(&info)
		}
		return info, err
	}}, nil
}

func TestConformanceMirrorMetadata(t *testing.T) {
	for _, tc := range []struct {
		chmod  bool
		change func(*gofs.Info)
		want   string
	}{
		{false, func(i *gofs.Info) { i.ModTimeKnown = false }, "tool timestamp"},
		{true, func(i *gofs.Info) { i.ModTime = i.ModTime.Add(1) }, "tool timestamp"},
		{true, func(i *gofs.Info) { i.ModeKnown = false }, "executable mode"},
		{true, func(i *gofs.Info) { i.Mode = 0700 }, "executable mode"},
		{true, func(i *gofs.Info) { i.Mode = 0755 }, "executable mode"},
	} {
		profile := testfs.FullProfile
		profile.Chmod = tc.chmod
		probe := &testfs.Control{Name: "scenario/rsync"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			return mirrorMetadata{testfs.ConformanceMemory(mem.NewMemory(), true), tc.change}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], tc.want) {
			t.Errorf("wanted %q, got %v", tc.want, probe.Diagnostics)
		}
	}
}
