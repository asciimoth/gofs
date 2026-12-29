package mem

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
)

// The fixture supplies a nested directory. All generated operations and
// observations go through the public interfaces.
func FuzzMemoryNamespace(f *testing.F) {
	f.Add([]byte{})
	// Capture the same directory through both views before and after creating
	// files through both views. Then refuse an occupied create and invalid opens.
	f.Add([]byte{2, 3, 8, 81, 74, 75, 9, 13, 28})
	// Snapshot before edits, after appends from each view, and after truncation
	// from each view. Also refuse append and truncate on a vacant name.
	f.Add([]byte{2, 3, 32, 67, 33, 66, 36, 3, 33, 2, 37, 2, 40, 45})
	f.Fuzz(func(t *testing.T, operations []byte) {
		ctx := context.Background()
		parent := memoryFixture()
		defer closeNamespaceHandle(t, parent)
		dirPath := gofs.MustPath("/dir")
		child, err := parent.Sub(ctx, dirPath)
		if err != nil {
			t.Fatal(err)
		}
		defer closeNamespaceHandle(t, child)
		views := [2]gofs.FS{parent, child}
		dirs := [2]gofs.Path{dirPath, gofs.Root()}
		names := [...]gofs.Name{gofs.MustName("inner"), gofs.MustName("link"), gofs.MustName("\xff"), gofs.MustName("a")}
		files := map[gofs.Name]string{names[0]: "old"}

		type snapshot struct {
			cursor gofs.Dir
			want   []gofs.Entry
			batch  int
		}
		var snapshots []snapshot
		for step, op := range operations[:min(len(operations), 64)] {
			view := int(op & 1)
			batch := 1 + int(op>>6)
			if op&2 != 0 {
				cursor := openNamespaceDir(t, views[view], dirs[view])
				defer closeNamespaceHandle(t, cursor)
				snapshots = append(snapshots, snapshot{cursor, namespaceEntries(files), batch})
				continue
			}

			name := names[(op>>3)&3]
			paths := [2]gofs.Path{gofs.MustPath("/dir/" + name.String()), gofs.MustPath("/" + name.String())}
			path, otherPath := paths[view], paths[1-view]
			previous, exists := files[name]
			opts := gofs.OpenOptions{Write: true}
			payload := strings.Repeat(string([]byte{op}), batch)
			updated := payload
			var wantErr error
			// Bits 2 and 5 select the open mode. Include Truncate on the two
			// exclusive cases so an erroneous open can expose a change in contents.
			switch op & 0x24 {
			case 0:
				opts.Create, opts.Exclusive, opts.Truncate = true, true, true
				if exists {
					wantErr = gofs.ErrExist
				}
			case 0x04:
				opts.Exclusive, opts.Truncate = true, true
				wantErr = gofs.ErrInvalidOptions
			case 0x20:
				opts.Append = true
				updated = previous + payload
			case 0x24:
				opts.Truncate = true
				payload, updated = "", ""
			}
			if wantErr == nil && !exists && !opts.Create {
				wantErr = gofs.ErrNotExist
			}
			handle, err := views[view].Open(ctx, path, opts)
			if wantErr != nil {
				code, effect := gofs.Classify(err)
				if handle != nil || !errors.Is(err, wantErr) || code != wantErr || effect != gofs.EffectNone {
					t.Fatalf("step %d: Open(%q) = (%v, %v), want nil and %v / EffectNone", step, path, handle, err, wantErr)
				}
			} else {
				if err != nil || handle == nil {
					t.Fatalf("step %d: Open(%q, %+v) = (%v, %v)", step, path, opts, handle, err)
				}
				defer closeNamespaceHandle(t, handle)
				if payload != "" {
					if n, err := handle.Write([]byte(payload)); n != len(payload) || err != nil {
						t.Fatalf("step %d: write %q = (%d, %v), want (%d, nil)", step, path, n, err, len(payload))
					}
				}
				files[name] = updated
			}

			// Check the other view before closing any successful writer. A
			// refused operation must also leave its listing and file unchanged.
			cursor := openNamespaceDir(t, views[1-view], dirs[1-view])
			checkNamespaceEntries(t, cursor, namespaceEntries(files), batch)
			closeNamespaceHandle(t, cursor)
			info, statErr := views[1-view].Lstat(ctx, otherPath)
			if want, present := files[name]; present {
				if statErr != nil || info.Kind != gofs.KindFile || !info.SizeKnown || info.Size != int64(len(want)) {
					t.Fatalf("step %d: Lstat(%q) = (%+v, %v), want file size %d", step, otherPath, info, statErr, len(want))
				}
				reader, err := views[1-view].Open(ctx, otherPath, gofs.OpenOptions{Read: true})
				if err != nil || reader == nil {
					t.Fatalf("step %d: open %q for read = (%v, %v)", step, otherPath, reader, err)
				}
				data, err := io.ReadAll(reader)
				closeNamespaceHandle(t, reader)
				if err != nil || string(data) != want {
					t.Fatalf("step %d: read %q = (%q, %v), want %q", step, otherPath, data, err, want)
				}
			} else if !errors.Is(statErr, gofs.ErrNotExist) {
				t.Fatalf("step %d: Lstat(%q) = (%+v, %v), want ErrNotExist", step, otherPath, info, statErr)
			}
		}
		for _, saved := range snapshots {
			checkNamespaceEntries(t, saved.cursor, saved.want, saved.batch)
		}
	})
}

func openNamespaceDir(t *testing.T, view gofs.FS, path gofs.Path) gofs.Dir {
	t.Helper()
	cursor, err := view.OpenDir(context.Background(), path)
	if err != nil || cursor == nil {
		t.Fatalf("OpenDir(%q) = (%v, %v)", path, cursor, err)
	}
	return cursor
}

func namespaceEntries(files map[gofs.Name]string) []gofs.Entry {
	entries := make([]gofs.Entry, 0, len(files))
	for name, data := range files {
		entries = append(entries, gofs.Entry{Name: name, Info: gofs.Info{
			Kind: gofs.KindFile, Mode: 0600, ModeKnown: true, Size: int64(len(data)), SizeKnown: true,
		}})
	}
	slices.SortFunc(entries, func(a, b gofs.Entry) int {
		return strings.Compare(a.Name.String(), b.Name.String())
	})
	return entries
}

func checkNamespaceEntries(t *testing.T, cursor gofs.Dir, want []gofs.Entry, batch int) {
	t.Helper()
	for len(want) > 0 {
		got, err := cursor.ReadDir(context.Background(), batch)
		if err != nil || len(got) == 0 || len(got) > min(batch, len(want)) || !slices.Equal(got, want[:len(got)]) {
			t.Fatalf("ReadDir(%d) = (%v, %v), remaining entries %v", batch, got, err, want)
		}
		want = want[len(got):]
	}
	if got, err := cursor.ReadDir(context.Background(), batch); len(got) != 0 || err != io.EOF {
		t.Fatalf("ReadDir(%d) after all entries = (%v, %v), want EOF", batch, got, err)
	}
}

func closeNamespaceHandle(t *testing.T, handle io.Closer) {
	t.Helper()
	if err := handle.Close(); err != nil {
		t.Error(err)
	}
}
