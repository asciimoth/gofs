package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/asciimoth/gofs"
)

func TestSnapshotDirBatchStorage(t *testing.T) {
	ctx := context.Background()
	for _, limits := range [][]int{{1, 1, 1}, {1, 0}, {2, 0}, {0}, {3}, {4}} {
		snapshot := []gofs.Entry{{Name: gofs.MustName("a")}, {Name: gofs.MustName("b")}, {Name: gofs.MustName("c")}}
		d := NewSnapshotDir(gofs.Root(), snapshot)
		offset := 0
		for _, limit := range limits {
			got, err := d.ReadDir(ctx, limit)
			if err != nil || len(got) == 0 || cap(got) != len(got) {
				t.Fatalf("ReadDir(%d) = %v, %v (cap %d)", limit, got, err, cap(got))
			}
			if shared := &got[0] == &snapshot[offset]; shared != (len(limits) == 1) {
				t.Fatalf("limits %v, offset %d, shared snapshot storage = %v", limits, offset, shared)
			}
			offset += len(got)
		}
		if offset != len(snapshot) || d.entries != nil {
			t.Fatalf("limits %v left %v after %d entries", limits, d.entries, offset)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d.path.IsValid() || d.eof {
			t.Fatalf("closed cursor retained path %q or EOF %t", d.path, d.eof)
		}
	}
}

func TestSnapshotDirCloseReleasesUnreadEntries(t *testing.T) {
	d := NewSnapshotDir(gofs.Root(), []gofs.Entry{{Name: gofs.MustName("a")}, {Name: gofs.MustName("b")}})
	first, err := d.ReadDir(context.Background(), 1)
	if err != nil || len(first) != 1 {
		t.Fatalf("first batch = %v, %v", first, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if batch, err := d.ReadDir(ctx, 1); len(batch) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %v, %v", batch, err)
	}
	if len(d.entries) != 1 {
		t.Fatalf("canceled read left %d unread entries, want 1", len(d.entries))
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d.entries != nil || first[0].Name != gofs.MustName("a") {
		t.Fatalf("closed cursor left %v unread entries or changed the first batch to %v", d.entries, first)
	}
}
