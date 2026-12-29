package mem

import (
	"context"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
)

func TestMemoryExistingOpenUsesSharedNamespace(t *testing.T) {
	v := memoryFixture()
	defer closeNamespaceHandle(t, v)
	path := gofs.MustPath("/dir/inner")
	child := v.root.dir.children[gofs.MustName("dir")].dir.children[gofs.MustName("inner")]

	// Create on an existing file needs neither an exclusive namespace
	// lock nor access to the file's bytes unless it truncates the file.
	v.mu.RLock()
	defer v.mu.RUnlock()
	child.mu.Lock()
	defer child.mu.Unlock()
	result := make(chan error, 1)
	go func() {
		f, err := v.Open(context.Background(), path, gofs.OpenOptions{Create: true, Write: true})
		if err == nil {
			err = f.Close()
		}
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("non-truncating open blocked on namespace or file data")
	}
}

func populateSnapshotDir(t *testing.T, v gofs.FS, dir gofs.Path) {
	t.Helper()
	for i := 0; i < inlineSnapshotSize+2; i++ {
		path, err := dir.Child(gofs.MustName(strconv.Itoa(i)))
		if err != nil {
			t.Fatal(err)
		}
		f, err := v.Open(context.Background(), path, gofs.OpenOptions{Create: true})
		if err != nil {
			t.Fatal(err)
		}
		closeNamespaceHandle(t, f)
	}
}

// Check the two inputs to the snapshot proof that the namespace and
// atomic cache models supply. Use real maps, including a replaced file
// that stays live through a handle.
func TestMemorySnapshotLockSets(t *testing.T) {
	ctx := context.Background()
	v := NewMemory().(*memoryFS)
	defer closeNamespaceHandle(t, v)
	left, right := gofs.MustPath("/left"), gofs.MustPath("/right")
	for _, path := range []gofs.Path{left, right} {
		if err := v.Mkdir(ctx, path, gofs.CreateSecurity{}); err != nil {
			t.Fatal(err)
		}
		populateSnapshotDir(t, v, path)
	}
	check := func() {
		t.Helper()
		seen := make(map[*memoryNode]string)
		for _, path := range []gofs.Path{left, right} {
			closeNamespaceHandle(t, openNamespaceDir(t, v, path))
			base, _ := path.Base()
			dir := v.root.dir.children[base].dir
			if dir.order == nil || len(dir.order.load()) != len(dir.children) {
				t.Fatalf("%s has no complete cached order", path)
			}
			for _, name := range dir.order.load() {
				file := dir.children[name]
				if file == nil {
					t.Fatalf("%s has stale cached name %q", path, name)
				}
				slot := path.String() + "/" + name.String()
				if prior, ok := seen[file]; ok {
					t.Fatalf("%s and %s would lock the same file", prior, slot)
				}
				seen[file] = slot
			}
		}
	}
	check()
	src, dst := gofs.MustPath("/left/0"), gofs.MustPath("/right/0")
	old, err := v.Open(ctx, dst, gofs.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeNamespaceHandle(t, old)
	if err := v.Rename(ctx, src, dst, gofs.RenameOptions{Replace: true}); err != nil {
		t.Fatal(err)
	}
	check()
	if err := v.Rename(ctx, dst, src, gofs.RenameOptions{}); err != nil {
		t.Fatal(err)
	}
	check()
}

// Hold the second file while OpenDir freezes the first. Queue a truncating
// Open behind the first reader. Any attempt by this scan to read-lock the
// first file again would now wait for the writer that needs it to finish.
func TestMemorySnapshotQueuedWriter(t *testing.T) {
	ctx := context.Background()
	v := NewMemory().(*memoryFS)
	populateSnapshotDir(t, v, gofs.Root())
	peer, err := v.Sub(ctx, gofs.Root())
	if err != nil {
		t.Fatal(err)
	}
	// Prime the cache so the next scan takes file locks in known order.
	closeNamespaceHandle(t, openNamespaceDir(t, v, gofs.Root()))
	first := v.root.dir.children[gofs.MustName("0")]
	second := v.root.dir.children[gofs.MustName("1")]
	results := make(chan error, 3)
	scan := func(view gofs.FS) {
		d, err := view.OpenDir(ctx, gofs.Root())
		if err == nil {
			err = d.Close()
		}
		results <- err
	}
	deadline := time.Now().Add(5 * time.Second)
	second.mu.Lock()
	go scan(v)
	for first.mu.TryLock() {
		first.mu.Unlock()
		if time.Now().After(deadline) {
			second.mu.Unlock()
			t.Fatal("snapshot did not freeze the first file")
		}
		runtime.Gosched()
	}
	go func() {
		f, err := peer.Open(ctx, gofs.MustPath("/0"), gofs.OpenOptions{Write: true, Truncate: true})
		if err == nil {
			err = f.Close()
		}
		results <- err
	}()
	for first.mu.TryRLock() {
		first.mu.RUnlock()
		if time.Now().After(deadline) {
			second.mu.Unlock()
			t.Fatal("writer did not queue behind the snapshot")
		}
		runtime.Gosched()
	}
	go scan(peer)
	second.mu.Unlock()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for range 3 {
		select {
		case err := <-results:
			if err != nil {
				t.Error(err)
			}
		case <-timer.C:
			t.Fatal("snapshots and queued writer did not drain")
		}
	}
	closeNamespaceHandle(t, peer)
	closeNamespaceHandle(t, v)
}
