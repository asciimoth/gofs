//go:build linux || (darwin && !ios)

package native_test

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
)

func TestLocalMoves(t *testing.T) {
	n := 8
	if os.Getenv("GOFS_LONG_MOVES") == "1" {
		n = 1000
	}
	for _, kind := range []string{"directory", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			checkMoves(t, unixMoveFixture, kind == "symlink", n)
		})
	}
}

// Fill a vacant slot at the last cancellation check. Even if the backend
// already observed absence, the rename itself must enforce no-replace.
func TestLocalRenameLateCollision(t *testing.T) {
	for _, kind := range []string{"file", "dangling-link"} {
		t.Run(kind, func(t *testing.T) {
			host := localTempDir(t)
			view := localView(t, host)
			testfs.OwnHandle(t, view)
			src, dst := gofs.MustPath("/source"), gofs.MustPath("/dir/winner")
			source, winner := host+src.String(), host+dst.String()
			testfs.CheckMutation(t, os.WriteFile(source, []byte("original"), 0600), nil)
			testfs.CheckMutation(t, os.Mkdir(host+"/dir", 0700), nil)
			call := &unixSubmission{ctx, 1, func() {
				if kind == "file" {
					testfs.CheckMutation(t, os.WriteFile(winner, []byte("claimed"), 0600), nil)
				} else {
					testfs.CheckMutation(t, os.Symlink("missing", winner), nil)
				}
			}}
			err := view.Rename(call, src, dst, gofs.RenameOptions{})
			requireLocalError(t, err, gofs.ErrExist)
			var failure *gofs.OpError
			if !errors.As(err, &failure) || failure.Op != "Rename" || failure.Path != src ||
				failure.NewPath != dst || !errors.Is(err, syscall.EEXIST) {
				t.Fatalf("lost rename operands or native collision: %v", err)
			}
			if data, err := os.ReadFile(source); err != nil || string(data) != "original" {
				t.Fatalf("source after collision = %q, %v", data, err)
			}
			if kind == "file" {
				if data, err := os.ReadFile(winner); err != nil || string(data) != "claimed" {
					t.Fatalf("winner after collision = %q, %v", data, err)
				}
			} else if text, err := os.Readlink(winner); err != nil || text != "missing" {
				t.Fatalf("link after collision = %q, %v", text, err)
			}
		})
	}
}

// Mkdir checks cancellation after acquiring the parent. Open also checks
// it at the start of selection, then again just before insertion.
type unixSubmission struct {
	context.Context
	remaining int
	move      func()
}

func (s *unixSubmission) Err() error {
	s.remaining--
	if s.remaining == 0 {
		s.move()
	}
	return s.Context.Err()
}

func unixMoveFixture(t *testing.T, link bool) moveFixture {
	host := localTempDir(t)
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
	swap := unixExchange(t, slot, peer)
	requests := make(chan chan error)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for response := range requests {
			response <- swap()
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
			return &unixSubmission{ctx, n, move}
		},
		outcomes: func(op string) ([]string, []string) {
			return unixMoveOutcomes(op, link)
		},
		refusal: unixMoveRefusal,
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
