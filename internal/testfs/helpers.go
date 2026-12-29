package testfs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/asciimoth/gofs"
)

var FilePath = gofs.MustPath("/file")

func OpenFile(t *testing.T, v gofs.FS, opts gofs.OpenOptions) gofs.File {
	t.Helper()
	f, err := v.Open(context.Background(), FilePath, opts)
	if err != nil {
		t.Fatal(err)
	}
	OwnHandle(t, f)
	return f
}

func WriteBytes(t *testing.T, f gofs.File, data []byte) {
	t.Helper()
	before := bytes.Clone(data)
	if n, err := f.Write(data); n != len(data) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if !bytes.Equal(data, before) {
		t.Fatalf("Write changed its input from %x to %x", before, data)
	}
}

// Read one byte beyond the expected content to distinguish EOF from
// excess data without reading forever if a broken cursor repeats bytes.
func CheckRemaining(t *testing.T, f gofs.File, want string) {
	t.Helper()
	got, err := io.ReadAll(io.LimitReader(f, int64(len(want))+1))
	if err != nil || string(got) != want {
		t.Fatalf("remaining bytes = %q, %v, want %q followed by EOF", got, err, want)
	}
}

// Allow tests to close a handle early while keeping cleanup on failure.
func OwnHandle(t *testing.T, h io.Closer) func() {
	t.Helper()
	release := sync.OnceFunc(func() {
		if err := h.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}

func CheckMutation(t *testing.T, err, want error) {
	t.Helper()
	if err == nil && want == nil {
		return
	}
	code, effect := gofs.Classify(err)
	if code != want || effect != gofs.EffectNone || !errors.Is(err, want) {
		t.Fatalf("got %v (code %v, effect %v), want %v without effects", err, code, effect, want)
	}
}

func FuzzMutations(f *testing.F, fresh func(*testing.T) gofs.FS, native bool) {
	f.Add("", "", []byte{}, false)
	f.Add("a", "./../missing/", []byte{0, 1, 2, 3, 4, 5, 6, 7}, true)
	f.Add("\xff", "a\x00b", []byte{255, 1, 13, 99, 9, 0, 0}, false)
	f.Add("a\\b", strings.Repeat("x", 256), []byte{1, 0, 4, 8, 3, 10, 6, 10, 11}, false)
	f.Add("x", "/absolute", []byte{0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, true)
	f.Fuzz(func(t *testing.T, name, target string, steps []byte, appendMode bool) {
		ctx := context.Background()
		v := fresh(t)
		OwnHandle(t, v)
		if len(name) > 80 {
			name = name[:80]
		}
		if len(target) > 512 {
			target = target[:512]
		}
		if len(steps) > 48 {
			steps = steps[:48]
		}
		dir := gofs.MustPath("/dir")
		CheckMutation(t, v.Mkdir(ctx, dir, gofs.CreateSecurity{Access: gofs.OwnerOnly}), nil)
		p, err := dir.Child(gofs.MustName("entry-" + strings.NewReplacer("/", "_", "\x00", "_").Replace(name)))
		CheckMutation(t, err, nil)
		h, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Read: true, Create: true, Append: appendMode, Coherent: true})
		CheckMutation(t, err, nil)
		OwnHandle(t, h)
		WriteBytes(t, h, []byte("abc"))
		CheckMutation(t, v.Rename(ctx, p, FilePath, gofs.RenameOptions{}), nil)
		opts := gofs.SymlinkOptions{Directory: appendMode}
		if !native {
			opts.Security = gofs.CreateSecurity{Access: gofs.OwnerOnly, Perm: gofs.WithMode(0400)}
		}
		err = v.CreateSymlink(ctx, p, gofs.NewLinkTarget(target), opts)
		if native && (target == "" || strings.IndexByte(target, 0) >= 0) {
			CheckMutation(t, err, gofs.ErrInvalidLink)
			_, err = v.Lstat(ctx, p)
			CheckMutation(t, err, gofs.ErrNotExist)
		} else {
			CheckMutation(t, err, nil)
			text, err := v.Readlink(ctx, p)
			if err != nil || text.String() != target {
				t.Fatalf("Readlink = %q, %v, want %q", text, err, target)
			}
			CheckMutation(t, v.Rename(ctx, p, FilePath, gofs.RenameOptions{}), gofs.ErrExist)
			CheckMutation(t, v.Remove(ctx, p), nil)
		}
		r, err := v.Open(ctx, FilePath, gofs.OpenOptions{Coherent: true})
		CheckMutation(t, err, nil)
		OwnHandle(t, r)
		CheckMutation(t, v.Remove(ctx, FilePath), nil)
		CheckMutation(t, v.Mkdir(ctx, FilePath, gofs.CreateSecurity{}), nil)
		data, offset := []byte("abc"), 3
		for i, b := range steps {
			switch b % 5 {
			case 0, 1:
				length := int(b >> 2)
				CheckMutation(t, h.Truncate(ctx, int64(length)), nil)
				data = append(data, make([]byte, max(0, length-len(data)))...)[:length]
			case 2:
				if appendMode {
					offset = len(data)
				}
				for len(data) <= offset {
					data = append(data, 0)
				}
				data[offset] = b
				offset++
				WriteBytes(t, h, []byte{b})
			case 3:
				CheckMutation(t, h.Truncate(ctx, -int64(b)-1), gofs.ErrInvalidOptions)
			case 4:
				var buf [1]byte
				n, err := h.Read(buf[:])
				if offset >= len(data) {
					if n != 0 || err != io.EOF {
						t.Fatalf("step %d: read past end = %d, %v", i, n, err)
					}
				} else {
					if n != 1 || err != nil || buf[0] != data[offset] {
						t.Fatalf("step %d: read at %d = %d, %x, %v", i, offset, n, buf, err)
					}
					offset++
				}
			}
			for _, file := range []gofs.File{h, r} {
				if size, err := file.Size(ctx); err != nil || size != int64(len(data)) {
					t.Fatalf("step %d: Size = %d, %v, want %d", i, size, err, len(data))
				}
			}
		}
		got, err := io.ReadAll(io.LimitReader(r, int64(len(data))+1))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("bytes = %x, %v, want %x", got, err, data)
		}
		CheckMutation(t, v.Remove(ctx, FilePath), nil)
		CheckMutation(t, v.Remove(ctx, dir), nil)
	})
}

func CheckClass(t *testing.T, err, want error, effect gofs.Effect) {
	t.Helper()
	code, got := gofs.Classify(err)
	if code != want || got != effect {
		t.Fatalf("Classify(%v) = (%v, %v), want (%v, %v)", err, code, got, want, effect)
	}
}

func CheckDiagnosticJSON(t *testing.T, value any, want map[string]any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("diagnostic = %s, %v, want %v", data, err, want)
	}
}

func CheckCanceledLookup(t *testing.T, v gofs.FS) {
	ctx := context.Background()
	t.Helper()
	plain, stop := context.WithCancel(ctx)
	stop()
	_, err := v.Lstat(plain, gofs.Root())
	var op *gofs.OpError
	if !errors.As(err, &op) || op.Unwrap() != context.Canceled {
		t.Fatalf("plain cancellation should retain a single cause, got %v", err)
	}
	c, cancel := context.WithCancelCause(ctx)
	cancel(gofs.ErrNotExist)
	info, err := v.Lstat(c, gofs.Root())
	if !errors.Is(err, context.Canceled) || !errors.Is(err, gofs.ErrNotExist) || info.IsDir() || info.IsRegular() || info.IsSymlink() {
		t.Fatalf("canceled root lookup = %+v, %v", info, err)
	}
	CheckClass(t, err, nil, gofs.EffectNone)
	CheckDiagnosticJSON(t, err, map[string]any{
		"Op": "Lstat", "Path": "/", "Stage": "context", "Effect": float64(gofs.EffectNone),
		"Err": errors.Join(context.Canceled, gofs.ErrNotExist).Error(),
	})
	if info, err := v.Lstat(ctx, gofs.Root()); err != nil || !info.IsDir() {
		t.Fatalf("live root lookup = %+v, %v", info, err)
	}
}

var FullProfile = gofs.ConformanceProfile{
	Writable: true, Exclusive: true, Truncate: true, Append: true,
	Coherent: true, KnownSize: true, Symlinks: true, ByteNames: true,
	Size: true, Resize: true, Mkdir: true, Remove: true, Rename: true, CreateSymlink: true,
	Chmod: true, LinkChmod: true, SetModTime: true, LinkSetModTime: true,
	Scenarios: gofs.ConformanceScenarios{Git: true, Database: true, Rsync: true, LogRotation: true},
}

// Control runs one named case and records its diagnostics. Fatalf stops
// only that case. Unexpected panics still fail the enclosing Go test.
type Control struct {
	Name        string
	Diagnostics []string
	cleanups    []func()
}

func (t *Control) Run(Name string, check func(*Control)) bool {
	if Name == t.Name {
		defer func() {
			// Finish the subtest before the caller inspects its Diagnostics.
			for len(t.cleanups) > 0 {
				last := len(t.cleanups) - 1
				cleanup := t.cleanups[last]
				t.cleanups = t.cleanups[:last]
				cleanup()
			}
			if v := recover(); v != nil && v != t {
				panic(v)
			}
		}()
		check(t)
	}
	return len(t.Diagnostics) == 0
}

func (t *Control) Cleanup(fn func()) {
	t.cleanups = append(t.cleanups, fn)
}

func (t *Control) Errorf(format string, args ...any) {
	t.Diagnostics = append(t.Diagnostics, fmt.Sprintf(format, args...))
}

func (t *Control) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	panic(t)
}

type PointerContext struct{ context.Context }

// SignalContext lets the test cancel after the operation has consulted the
// context and before the tree lock is available.
type SignalContext struct {
	context.Context
	Observed chan struct{}
	once     sync.Once
}

func (c *SignalContext) Done() <-chan struct{} {
	done := c.Context.Done()
	c.once.Do(func() { close(c.Observed) })
	return done
}

func (c *SignalContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.Observed) })
	return err
}
