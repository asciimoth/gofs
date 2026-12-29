package gofs_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

// Simulate a backend that re-resolves the original name for Size instead
// of querying the file it opened. This works until the name is reused.
type sizeByName struct {
	gofs.File
	view gofs.FS
	path gofs.Path
}

func (f sizeByName) Size(ctx context.Context) (int64, error) {
	info, err := f.view.Lstat(ctx, f.path)
	return info.Size, err
}

type faultyHeldOpen struct {
	gofs.FS
	path   gofs.Path
	writer bool
	wrap   func(gofs.File) gofs.File
}

func (v faultyHeldOpen) Open(ctx context.Context, path gofs.Path, o gofs.OpenOptions) (gofs.File, error) {
	f, err := v.FS.Open(ctx, path, o)
	if err == nil && path == v.path && o.Coherent && o.Write == v.writer {
		f = v.wrap(f)
	}
	return f, err
}

func TestConformanceHeldLength(t *testing.T) {
	for _, change := range []struct {
		name, path, data string
	}{
		{"rename", "/file", "a\x00x\x00\x00"},
		{"unlink", "/dir/inner", "inside"},
	} {
		path := gofs.MustPath(change.path)
		for _, fault := range []struct {
			name   string
			writer bool
			want   string
			wrap   func(gofs.FS, gofs.File) gofs.File
		}{
			{"writer-size", true, fmt.Sprintf("Size = 11, want %d", len(change.data)), func(v gofs.FS, f gofs.File) gofs.File {
				return sizeByName{f, v, path}
			}},
			{"reader-size", false, fmt.Sprintf("Size = 11, want %d", len(change.data)), func(v gofs.FS, f gofs.File) gofs.File {
				return sizeByName{f, v, path}
			}},
			{"skipped-resize", true, fmt.Sprintf("Size = %d, want 2", len(change.data)), func(_ gofs.FS, f gofs.File) gofs.File {
				return skippedResize{f, 2}
			}},
			{"stale-reader", false, "read excess data", func(_ gofs.FS, f gofs.File) gofs.File {
				return faultyFile{f, strings.NewReader(change.data).Read}
			}},
		} {
			t.Run(change.name+"/"+fault.name, func(t *testing.T) {
				probe := &testfs.Control{Name: "length"}
				gofs.RunConformance(probe, testfs.FullProfile, func(*testfs.Control) gofs.FS {
					v := testfs.ConformanceMemory(mem.NewMemory(), true)
					return faultyHeldOpen{v, path, fault.writer, func(f gofs.File) gofs.File {
						return fault.wrap(v, f)
					}}
				})
				if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], fault.want) {
					t.Fatalf("diagnostics = %q, want %q", probe.Diagnostics, fault.want)
				}
			})
		}
	}
}

// When removal would be blocked, length still needs to exercise an open
// writer in place. With unlink available it should use the unlinked file.
func TestConformanceHeldLengthWithoutRename(t *testing.T) {
	for _, tc := range []struct {
		remove, blocked bool
		path            string
	}{
		{false, false, "/file"},
		{true, true, "/file"},
		{true, false, "/dir/inner"},
	} {
		profile := testfs.FullProfile
		profile.Rename, profile.Remove, profile.NoOpenRemove = false, tc.remove, tc.blocked
		probe := &testfs.Control{Name: "length"}
		gofs.RunConformance(probe, profile, func(*testfs.Control) gofs.FS {
			v := testfs.ConformanceMemory(mem.NewMemory(), true)
			return faultyHeldOpen{v, gofs.MustPath(tc.path), true, func(f gofs.File) gofs.File {
				return skippedResize{f, 2}
			}}
		})
		if len(probe.Diagnostics) != 1 || !strings.Contains(probe.Diagnostics[0], "want 2") {
			t.Fatalf("%+v: %v", tc, probe.Diagnostics)
		}
	}
}
