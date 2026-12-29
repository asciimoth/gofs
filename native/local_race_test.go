package native_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"runtime"
	"slices"
	"testing"

	"github.com/asciimoth/gofs"
)

// Platform fixtures own the namespace actor, submission barriers, native
// error checks and host observations. Trees keep their identities A and B
// across exchanges. In link cases B stays outside the view throughout.
type moveFixture struct {
	root         gofs.FS
	link         bool
	exchange     func() <-chan error
	beforeSubmit func(op string, move func()) context.Context
	outcomes     func(op string) (concurrent, afterSelection []string)
	refusal      func(*gofs.OpError) string
	inspect      func(swapped bool) [2]moveTree
	remove       func(tree int)
}

// Keep the entry kind distinct from the bytes read from a regular file.
type moveTree map[string]moveEntry

type moveEntry struct {
	directory bool
	data      string
}

type moveOrder struct {
	name    string
	allowed []string
	n       int
}

var (
	raceSlot = gofs.MustPath("/slot")
	racePath = gofs.MustPath("/slot/marker")
	raceNew  = gofs.MustPath("/slot/new")
)

func checkMoves(t *testing.T, newFixture func(*testing.T, bool) moveFixture, link bool, repetitions int) {
	replacement := "B"
	if link {
		replacement = "symlink"
	}
	for _, op := range []string{"Open", "Sub", "Create", "Exclusive", "Mkdir"} {
		t.Run(op, func(t *testing.T) {
			f := newFixture(t, link)
			bound, err := f.root.Sub(ctx, raceSlot)
			if err != nil {
				t.Fatal(err)
			}
			defer closeRaceHandle(t, bound)
			// Each backend specifies its permitted races and moved-parent
			// behavior. Both fully ordered cases have the same result everywhere.
			stress, afterSelection := f.outcomes(op)
			orders := []moveOrder{
				{"operation first", []string{"A"}, 1},
				{"exchange first", []string{replacement}, 1},
				{"concurrent", stress, repetitions},
			}
			if op == "Create" || op == "Exclusive" || op == "Mkdir" {
				orders = append(orders, moveOrder{"after parent selection", afterSelection, 1})
			}
			for _, order := range orders {
				t.Logf("%s allowed=%v", order.name, order.allowed)
				counts := map[string]int{}
				for i := 0; i < order.n; i++ {
					got := f.run(t, bound, op, order.name, i)
					if !slices.Contains(order.allowed, got) {
						t.Fatalf("%s iteration %d: outcome %q", order.name, i, got)
					}
					counts[got]++
				}
				t.Logf("%s iterations=%d outcomes=%v", order.name, order.n, counts)
			}
		})
	}
}

func (f moveFixture) run(t *testing.T, bound gofs.FS, op, order string, iteration int) string {
	t.Helper()
	call := ctx
	moved := false
	move := func() {
		if moved {
			t.Fatal("duplicate exchange")
		}
		if err := <-f.exchange(); err != nil {
			t.Fatal(err)
		}
		moved = true
	}
	var pending <-chan error
	switch order {
	case "exchange first":
		move()
	case "concurrent":
		pending = f.exchange()
		// The sender often gets through lookup before the actor runs.
		// Alternate who gets a head start without waiting for completion.
		if iteration%2 != 0 {
			runtime.Gosched()
		}
	case "after parent selection":
		call = f.beforeSubmit(op, move)
	}

	var file gofs.File
	var child gofs.FS
	var err error
	method, path := op, raceNew
	switch op {
	case "Open":
		path = racePath
		file, err = f.root.Open(call, path, gofs.OpenOptions{})
	case "Sub":
		path = raceSlot
		child, err = f.root.Sub(call, path)
	case "Mkdir":
		err = f.root.Mkdir(call, path, gofs.CreateSecurity{})
	case "Create", "Exclusive":
		method = "Open"
		file, err = f.root.Open(call, path, gofs.OpenOptions{
			Write: true, Create: true, Exclusive: op == "Exclusive",
		})
	default:
		t.Fatalf("unknown move operation %q", op)
	}
	if pending != nil {
		if actorErr := <-pending; actorErr != nil {
			t.Fatal(actorErr)
		}
		moved = true
	} else if order == "operation first" {
		move()
	}
	if !moved {
		t.Fatal("submission barrier did not run")
	}

	// The actor is parked until inspection and cleanup finish.
	var got string
	var created moveEntry
	switch {
	case err != nil:
		if child != nil || file != nil {
			t.Fatal("handle returned with failure")
		}
		got = f.checkRefusal(t, method, path, err)
	case op == "Open":
		got = raceContents(t, file)
	case op == "Sub":
		got = raceMarker(t, child)
		closeRaceHandle(t, child)
	case op == "Mkdir":
		created.directory = true
	default:
		created.data = "created"
		if n, err := io.WriteString(file, created.data); n != len(created.data) || err != nil {
			t.Fatal(n, err)
		}
		closeRaceHandle(t, file)
	}

	trees := f.inspect(true)
	want := [2]moveTree{{"marker": {data: "A"}}, {"marker": {data: "B"}}}
	index := -1
	if created != (moveEntry{}) {
		for j, tree := range trees {
			if _, ok := tree["new"]; ok {
				if index >= 0 {
					t.Fatal("created in both trees")
				}
				index = j
				got = want[j]["marker"].data
				want[j]["new"] = created
			}
		}
		if index < 0 {
			t.Fatalf("%s succeeded but neither tree contains the new entry", op)
		}
	}
	if !maps.Equal(trees[0], want[0]) || !maps.Equal(trees[1], want[1]) {
		t.Fatalf("%s: outcome %q, trees %v, want %v", order, got, trees, want)
	}
	if marker := raceMarker(t, bound); marker != "A" {
		t.Fatalf("bound subview changed to %q", marker)
	}
	fresh, err := f.root.Open(ctx, racePath, gofs.OpenOptions{})
	if f.link {
		if fresh != nil || f.checkRefusal(t, "Open", racePath, err) != "symlink" {
			t.Fatalf("fresh lookup through link = %v, %v", fresh, err)
		}
	} else if err != nil || raceContents(t, fresh) != "B" {
		t.Fatalf("fresh lookup missed replacement: %v", err)
	}
	if index >= 0 {
		f.remove(index)
		delete(want[index], "new")
	}
	if err := <-f.exchange(); err != nil {
		t.Fatal(err)
	}
	reset := f.inspect(false)
	if !maps.Equal(reset[0], want[0]) || !maps.Equal(reset[1], want[1]) {
		t.Fatalf("cleanup left %v", reset)
	}
	return got
}

// Even a failed parent lookup must report the public operation and its
// full operand. The fixture checks the native cause and permitted effect.
func (f moveFixture) checkRefusal(t *testing.T, method string, path gofs.Path, err error) string {
	t.Helper()
	var op *gofs.OpError
	if !errors.As(err, &op) || op == nil || op.Op != method || op.Path != path || op.NewPath != (gofs.Path{}) {
		t.Fatalf("expected a refusal for %s %s, got %v", method, path, err)
	}
	got := f.refusal(op)
	if code, effect := gofs.Classify(err); got == "" || code != op.Code || effect != op.Effect {
		t.Fatalf("unexpected refusal %v (%v, %v)", err, code, effect)
	}
	return got
}

func raceMarker(t *testing.T, v gofs.FS) string {
	t.Helper()
	file, err := v.Open(ctx, gofs.MustPath("/marker"), gofs.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return raceContents(t, file)
}

func raceContents(t *testing.T, file gofs.File) string {
	t.Helper()
	data, err := io.ReadAll(file)
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	if string(data) != "A" && string(data) != "B" {
		t.Fatalf("unexpected marker %q", data)
	}
	return string(data)
}

func closeRaceHandle(t *testing.T, h io.Closer) {
	t.Helper()
	if err := h.Close(); err != nil {
		t.Error(err)
	}
}
