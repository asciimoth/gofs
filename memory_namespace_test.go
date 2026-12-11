package gofs

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// The fixture supplies a nested directory. All generated operations and
// observations go through the public interfaces.
func FuzzMemoryNamespace(f *testing.F) {
	f.Add([]byte{})
	// Capture the same directory through both views before and after creating
	// files through both views. Then refuse an occupied create and invalid opens.
	f.Add([]byte{2, 3, 8, 81, 74, 75, 9, 13, 28})
	f.Fuzz(func(t *testing.T, operations []byte) {
		ctx := context.Background()
		parent := memoryFixture()
		defer closeNamespaceHandle(t, parent)
		dirPath := MustPath("/dir")
		child, err := parent.Sub(ctx, dirPath)
		if err != nil {
			t.Fatal(err)
		}
		defer closeNamespaceHandle(t, child)
		views := [2]FS{parent, child}
		dirs := [2]Path{dirPath, Root()}
		names := [...]Name{MustName("inner"), MustName("link"), MustName("\xff"), MustName("a")}
		files := map[Name]string{names[0]: "old"}

		type snapshot struct {
			cursor Dir
			want   []Entry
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
			paths := [2]Path{MustPath("/dir/" + name.String()), MustPath("/" + name.String())}
			path, otherPath := paths[view], paths[1-view]
			_, exists := files[name]
			// Exclusive without Create is invalid. Truncate makes a wrongly
			// accepted open observable even if it returns an error afterward.
			opts := OpenOptions{Write: true, Create: op&4 == 0, Exclusive: true, Truncate: true}
			var wantErr error
			switch {
			case !opts.Create:
				wantErr = ErrInvalidOptions
			case exists:
				wantErr = ErrExist
			}
			handle, err := views[view].Open(ctx, path, opts)
			if wantErr != nil {
				code, effect := Classify(err)
				if handle != nil || !errors.Is(err, wantErr) || code != wantErr || effect != EffectNone {
					t.Fatalf("step %d: Open(%q) = (%v, %v), want nil and %v / EffectNone", step, path, handle, err, wantErr)
				}
			} else {
				if err != nil || handle == nil {
					t.Fatalf("step %d: create %q = (%v, %v)", step, path, handle, err)
				}
				content := strings.Repeat(string([]byte{op}), batch)
				n, err := handle.Write([]byte(content))
				closeNamespaceHandle(t, handle)
				if n != len(content) || err != nil {
					t.Fatalf("step %d: write %q = (%d, %v), want (%d, nil)", step, path, n, err, len(content))
				}
				files[name] = content
			}

			// The other view must see the exact listing and affected contents
			// after this call, including when the call was refused.
			cursor := openNamespaceDir(t, views[1-view], dirs[1-view])
			checkNamespaceEntries(t, cursor, namespaceEntries(files), batch)
			closeNamespaceHandle(t, cursor)
			if want, present := files[name]; present {
				reader, err := views[1-view].Open(ctx, otherPath, OpenOptions{Read: true})
				if err != nil || reader == nil {
					t.Fatalf("step %d: open %q for read = (%v, %v)", step, otherPath, reader, err)
				}
				data, err := io.ReadAll(reader)
				closeNamespaceHandle(t, reader)
				if err != nil || string(data) != want {
					t.Fatalf("step %d: read %q = (%q, %v), want %q", step, otherPath, data, err, want)
				}
			}
		}
		for _, saved := range snapshots {
			checkNamespaceEntries(t, saved.cursor, saved.want, saved.batch)
		}
	})
}

func openNamespaceDir(t *testing.T, view FS, path Path) Dir {
	t.Helper()
	cursor, err := view.OpenDir(context.Background(), path)
	if err != nil || cursor == nil {
		t.Fatalf("OpenDir(%q) = (%v, %v)", path, cursor, err)
	}
	return cursor
}

func namespaceEntries(files map[Name]string) []Entry {
	entries := make([]Entry, 0, len(files))
	for name, data := range files {
		entries = append(entries, Entry{Name: name, Info: Info{
			Kind: KindFile, Mode: 0600, ModeKnown: true, Size: int64(len(data)), SizeKnown: true,
		}})
	}
	slices.SortFunc(entries, func(a, b Entry) int {
		return strings.Compare(a.Name.String(), b.Name.String())
	})
	return entries
}

func checkNamespaceEntries(t *testing.T, cursor Dir, want []Entry, batch int) {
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
