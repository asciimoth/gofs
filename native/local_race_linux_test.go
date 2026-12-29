package native_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/asciimoth/gofs"
)

func TestLocalMoves(t *testing.T) {
	n := 8
	if os.Getenv("GOFS_LONG_MOVES") == "1" {
		n = 1000
	}
	for _, kind := range []string{"directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			checkMoves(t, linuxMoveFixture, kind == "symlink", n)
		})
	}
}

// Mkdir checks cancellation after acquiring the parent. Open also checks
// it at the start of selection, then again just before scoped insertion.
type linuxSubmission struct {
	context.Context
	remaining int
	move      func()
}

func (s *linuxSubmission) Err() error {
	s.remaining--
	if s.remaining == 0 {
		s.move()
	}
	return s.Context.Err()
}

func linuxMoveFixture(t *testing.T, link bool) moveFixture {
	host := t.TempDir()
	view, outside := host+"/view", host+"/outside"
	slot, peer := view+"/slot", outside
	for name, data := range map[string]string{slot: "A", outside: "B"} {
		if err := os.MkdirAll(name, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name+"/marker", []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if link {
		peer = host + "/link"
		if err := os.Symlink(outside, peer); err != nil {
			t.Fatal(err)
		}
	}
	v := localView(t, view)
	t.Cleanup(func() { localClose(t, v) })

	// Each request issues one atomic exchange. Buffered replies let the
	// actor stop even if a failed assertion abandons a pending exchange.
	requests := make(chan chan error)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for response := range requests {
			response <- unix.Renameat2(unix.AT_FDCWD, slot, unix.AT_FDCWD, peer, unix.RENAME_EXCHANGE)
		}
	}()
	t.Cleanup(func() {
		close(requests)
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("exchange actor failed to stop")
		}
	})

	paths := func(swapped bool) [2]string {
		a, b := slot, peer
		if swapped {
			a, b = peer, slot
		}
		if link {
			if text, err := os.Readlink(b); err != nil || text != outside {
				t.Fatalf("replacement link = %q, %v", text, err)
			}
			b = outside
		}
		return [2]string{a, b}
	}
	return moveFixture{
		root: v, link: link,
		exchange: func() <-chan error {
			response := make(chan error, 1)
			requests <- response
			return response
		},
		beforeSubmit: func(op string, move func()) context.Context {
			n := 2
			if op == "Mkdir" {
				n = 1
			}
			return &linuxSubmission{ctx, n, move}
		},
		outcomes: func(op string) ([]string, []string) {
			return linuxMoveOutcomes(op, link)
		},
		refusal: linuxMoveRefusal,
		inspect: func(swapped bool) [2]moveTree {
			var result [2]moveTree
			for i, dir := range paths(swapped) {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				result[i] = moveTree{}
				for _, entry := range entries {
					path := dir + "/" + entry.Name()
					if entry.IsDir() {
						if children, err := os.ReadDir(path); err != nil || len(children) != 0 {
							t.Fatal(children, err)
						}
						result[i][entry.Name()] = moveEntry{directory: true}
					} else {
						if !entry.Type().IsRegular() {
							t.Fatalf("unexpected entry %s", path)
						}
						data, err := os.ReadFile(path)
						if err != nil {
							t.Fatal(err)
						}
						result[i][entry.Name()] = moveEntry{data: string(data)}
					}
				}
			}
			return result
		},
		remove: func(tree int) {
			if err := os.Remove(paths(true)[tree] + "/new"); err != nil {
				t.Fatal(err)
			}
		},
	}
}

// The exchange has no vacant interval. Mkdir retains its selected parent,
// while both file creates submit the full path from the view root. A link
// at submission can give an uncertain effect even with both trees intact.
func linuxMoveOutcomes(op string, link bool) (concurrent, afterSelection []string) {
	replacement, submitted := "B", "B"
	if link {
		replacement, submitted = "symlink", "insert refused"
	}
	concurrent = []string{"A", replacement, "scope refusal", "lookup EAGAIN"}
	switch op {
	case "Open":
		if link {
			concurrent = append(concurrent, "scope then link")
		} else {
			concurrent = append(concurrent, "scope then file")
		}
	case "Create", "Exclusive":
		afterSelection = []string{submitted}
		concurrent = append(concurrent, "insert scope refusal")
		if link {
			concurrent = append(concurrent, submitted)
		}
		if op == "Create" {
			concurrent = append(concurrent, "vacancy and scope")
			if link {
				concurrent = append(concurrent, "vacancy then link")
			}
		}
	case "Mkdir":
		afterSelection = []string{"A"}
	}
	return concurrent, afterSelection
}

func linuxMoveRefusal(op *gofs.OpError) string {
	code, effect := op.Code, op.Effect
	if effect == gofs.EffectNone {
		switch {
		case code == gofs.ErrSymlink && op.Err == unix.ELOOP:
			return "symlink"
		case code == gofs.ErrEscape && op.Err == unix.EXDEV:
			return "scope refusal"
		case code == nil && op.Err == unix.EAGAIN:
			return "lookup EAGAIN"
		}
	}
	if code != nil {
		return ""
	}
	// The exchange can separate kernel admission from confirmation.
	// Disagreeing lookups preserve the native causes without assigning
	// either portable code. No mutation has been submitted yet.
	if effect == gofs.EffectNone {
		switch op.Stage {
		case "open existing file":
			if op.Err == unix.EXDEV {
				return "scope then file"
			}
		case "confirm lookup":
			switch {
			case errors.Is(op.Err, unix.EXDEV) && errors.Is(op.Err, unix.ELOOP):
				return "scope then link"
			case errors.Is(op.Err, unix.ENOENT) && errors.Is(op.Err, unix.EXDEV):
				return "vacancy and scope"
			case errors.Is(op.Err, unix.ENOENT) && errors.Is(op.Err, unix.ELOOP):
				return "vacancy then link"
			}
		}
	}
	if effect == gofs.EffectUnknown && op.Stage == "insert" {
		if op.Err == unix.ELOOP {
			return "insert refused"
		}
		if op.Err == unix.EXDEV || op.Err == unix.EAGAIN {
			return "insert scope refusal"
		}
	}
	return ""
}
