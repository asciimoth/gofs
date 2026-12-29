package gofs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/scanner"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/testfs"
	"github.com/asciimoth/gofs/mem"
)

var coreCodes = []error{
	gofs.ErrInvalidPath, gofs.ErrInvalidName, gofs.ErrNameTooLong, gofs.ErrInvalidLink, gofs.ErrInvalidOptions,
	gofs.ErrNotExist, gofs.ErrExist, gofs.ErrNotDir, gofs.ErrIsDir, gofs.ErrNotEmpty,
	gofs.ErrNotSymlink, gofs.ErrSameFile, gofs.ErrSymlink, gofs.ErrSymlinkLoop, gofs.ErrEscape,
	gofs.ErrPermission, gofs.ErrNotSupported, gofs.ErrCrossDevice, gofs.ErrConflict,
	gofs.ErrLocked, gofs.ErrClosed,
}

type lookalike struct{ error }

func (lookalike) Is(error) bool { return true }

// The type is comparable, but this particular value cannot be compared safely.
type extensionError struct{ payload any }

func (extensionError) Error() string { return "extension error" }

func TestMemoryNestedCancellationCause(t *testing.T) {
	// The cause's fields are opaque to the filesystem. Only its identity
	// relative to the context sentinel matters.
	var payload any = []byte("stop")
	for i := 0; i < 4096; i++ {
		payload = extensionError{payload}
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(extensionError{payload})
	view := mem.NewMemory()
	defer view.Close()
	f, err := view.Open(ctx, gofs.MustPath("/file"), gofs.OpenOptions{Create: true})
	var cause extensionError
	if f != nil || !errors.Is(err, context.Canceled) || !errors.As(err, &cause) {
		t.Fatalf("Open = (%v, %v), want cancellation with the original cause", f, err)
	}
	if _, err := view.Lstat(context.Background(), gofs.MustPath("/file")); err != gofs.ErrNotExist {
		t.Fatalf("Lstat after canceled create = %v, want ErrNotExist", err)
	}
}

func TestNonComparableCause(t *testing.T) {
	cause := scanner.ErrorList{&scanner.Error{Msg: "invalid token"}}
	err := &gofs.OpError{Code: gofs.ErrInvalidOptions, Effect: gofs.EffectNone, Err: cause}
	testfs.CheckClass(t, err, gofs.ErrInvalidOptions, gofs.EffectNone)
	if !errors.Is(err, gofs.ErrInvalidOptions) || !strings.Contains(err.Error(), cause.Error()) {
		t.Fatal("lost code or scanner diagnostic", err)
	}
	checkCause := func(err error) {
		t.Helper()
		var got scanner.ErrorList
		if !errors.As(err, &got) || len(got) != 1 || got[0] != cause[0] {
			t.Fatalf("lost original scanner error in %v", err)
		}
	}
	checkCause(err.Unwrap())

	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(cause)
	view := mem.NewMemory()
	defer view.Close()
	_, canceled := view.Lstat(ctx, gofs.Root())
	if !errors.Is(canceled, context.Canceled) {
		t.Fatalf("Lstat returned %v, want cancellation", canceled)
	}
	testfs.CheckClass(t, canceled, nil, gofs.EffectNone)
	checkCause(canceled)
}

type emptyArrayError [0]struct{ Bytes []byte }

func (emptyArrayError) Error() string { return "empty array" }

// The value occupies no storage, regardless of its element count.
type zeroSizeArrayError [1 << 30]struct{}

func (zeroSizeArrayError) Error() string { return "zero-size array" }

func TestZeroSizeArrayErrorComparability(t *testing.T) {
	code := zeroSizeArrayError{}
	e := &gofs.OpError{Code: code, Effect: gofs.EffectNone}
	testfs.CheckClass(t, e, code, gofs.EffectNone)
}

func TestComparableExtensionCode(t *testing.T) {
	for _, code := range []extensionError{{nil}, {"text"}, {[2]any{nil, "text"}}} {
		e := &gofs.OpError{Code: code, Effect: gofs.EffectNone}
		testfs.CheckClass(t, e, code, gofs.EffectNone)
		if !e.Is(code) || e.Is(extensionError{"different"}) || e.Is(extensionError{[]byte("text")}) {
			t.Fatalf("incorrect identity match for %#v", code)
		}
	}
}

func TestEmptyArrayErrorComparability(t *testing.T) {
	for _, code := range []error{emptyArrayError{}, extensionError{[1]any{emptyArrayError{}}}} {
		e := &gofs.OpError{Code: code, Err: code, Effect: gofs.EffectNone}
		testfs.CheckClass(t, e, nil, gofs.EffectUnknown)
		if e.Is(code) || e.Error() == "" {
			t.Fatal("invalid diagnostic for non-comparable code")
		}
	}
}

type joined []error

func (joined) Error() string     { return "joined" }
func (j joined) Unwrap() []error { return j }

func TestCoreCodes(t *testing.T) {
	if gofs.ErrNotExist != fs.ErrNotExist || gofs.ErrExist != fs.ErrExist ||
		gofs.ErrClosed != fs.ErrClosed || gofs.ErrPermission != fs.ErrPermission ||
		gofs.ErrNotSupported != errors.ErrUnsupported {
		t.Fatal("standard sentinel identity lost")
	}
	seen := map[error]bool{}
	for _, code := range coreCodes {
		if strings.TrimSpace(code.Error()) == "" {
			t.Fatalf("sentinel %d has no diagnostic", len(seen))
		}
		if seen[code] {
			t.Fatalf("duplicate sentinel %v", code)
		}
		seen[code] = true
		for _, err := range []error{code, fmt.Errorf("trace: %w", code), errors.Join(code)} {
			testfs.CheckClass(t, err, code, gofs.EffectNone)
		}
		testfs.CheckClass(t, errors.New(code.Error()), nil, gofs.EffectUnknown)
		testfs.CheckClass(t, lookalike{code}, nil, gofs.EffectUnknown)
	}
}

func TestOpError(t *testing.T) {
	var absent *gofs.OpError
	if absent.Error() == "" || absent.Unwrap() != nil || absent.Is(io.EOF) {
		t.Fatal("invalid nil-receiver behavior")
	}
	bad := extensionError{[]int{1}}
	for _, err := range []error{nil, absent, io.EOF, context.Canceled, bad, joined{},
		errors.Join(io.EOF, gofs.ErrNotExist), errors.Join(gofs.ErrNotExist, gofs.ErrNotExist),
		&gofs.OpError{Effect: 255}, &gofs.OpError{Code: bad, Effect: gofs.EffectNone}} {
		testfs.CheckClass(t, err, nil, gofs.EffectUnknown)
	}
	if (&gofs.OpError{Code: bad}).Is(bad) || (&gofs.OpError{Code: gofs.ErrExist}).Is(bad) ||
		(&gofs.OpError{Code: gofs.ErrExist}).Is(nil) || (&gofs.OpError{}).Is(io.EOF) {
		t.Fatal("unexpected code match")
	}
	if (&gofs.OpError{}).Error() == "" {
		t.Fatal("missing diagnostic")
	}
	adapter := errors.New("revision mismatch")
	e := &gofs.OpError{
		Op: "rename", Stage: "publish", Path: gofs.MustPath("/a/\xff"),
		NewPath: gofs.MustPath("/b"), Component: gofs.MustPath("/a"),
		Code: adapter, Effect: gofs.EffectPartial, Err: errors.Join(io.EOF, gofs.ErrNotExist),
	}
	msg := e.Error()
	for _, part := range []string{e.Op, formatText(t, e.Path.Display), formatText(t, e.NewPath.Display), formatText(t, e.Component.Display),
		e.Stage, adapter.Error(), e.Err.Error()} {
		_, after, ok := strings.Cut(msg, part)
		if !ok {
			t.Fatalf("missing or out of order %q in %q", part, e.Error())
		}
		msg = after
	}
	for _, target := range []error{adapter, io.EOF, gofs.ErrNotExist} {
		if !errors.Is(e, target) {
			t.Fatalf("lost cause or code %v", target)
		}
	}
	testfs.CheckClass(t, adapter, nil, gofs.EffectUnknown)
	testfs.CheckClass(t, errors.Join(e), adapter, gofs.EffectPartial)
	outer := &gofs.OpError{Effect: gofs.EffectApplied, Err: e}
	wrapped := fmt.Errorf("trace: %w", outer)
	testfs.CheckClass(t, wrapped, nil, gofs.EffectApplied)
	var boundary *gofs.OpError
	if !errors.As(wrapped, &boundary) || boundary != outer || outer.Unwrap() != e {
		t.Fatal("lost the operation boundary or its cause")
	}
	if !errors.Is(wrapped, adapter) {
		t.Fatal("lost the inner code through the outer boundary")
	}
	testfs.CheckClass(t, &gofs.OpError{Code: bad, Effect: gofs.EffectNone, Err: e}, nil, gofs.EffectUnknown)
	testfs.CheckClass(t, &gofs.OpError{Code: gofs.ErrNotExist, Effect: 255, Err: e}, nil, gofs.EffectUnknown)
	testfs.CheckClass(t, &gofs.OpError{Code: gofs.ErrNotExist, Effect: gofs.EffectUnknown}, gofs.ErrNotExist, gofs.EffectUnknown)
	canceled := &gofs.OpError{Effect: gofs.EffectNone, Err: context.Canceled}
	testfs.CheckClass(t, canceled, nil, gofs.EffectNone)
	if !errors.Is(canceled, context.Canceled) {
		t.Fatal("lost the cancellation cause")
	}
}

type formattingCause struct{ op *gofs.OpError }

func (c formattingCause) Error() string {
	c.op.Code = gofs.ErrPermission
	return "cause"
}

func TestOpErrorCodeDuringFormatting(t *testing.T) {
	// A cause can run caller code. Only compare it with a code that
	// was actually printed before formatting the cause.
	e := &gofs.OpError{}
	e.Err = formattingCause{op: e}
	if got := e.Error(); got != "cause" {
		t.Fatalf("Error() = %q", got)
	}
}

func TestOpErrorCodeAndCauseDiagnostic(t *testing.T) {
	code := gofs.ErrNotExist
	e := &gofs.OpError{Op: "open", Path: gofs.MustPath("/a"), Code: code, Err: code}
	want := "open: \"/a\": " + code.Error()
	if got := e.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	e.Err = nil
	if got := e.Error(); got != want {
		t.Fatalf("Error() without a cause = %q, want %q", got, want)
	}
	distinct := errors.New(code.Error())
	e.Err = distinct
	if e.Error() != want || !errors.Is(e, distinct) || !errors.Is(e, code) {
		t.Fatalf("repeated text or lost error identity: %v", e)
	}
	testfs.CheckDiagnosticJSON(t, e, map[string]any{
		"Op": "open", "Path": "/a", "Code": code.Error(), "Err": code.Error(), "Effect": float64(0),
	})
	// Distinct causes still carry their own context, even when they match the code.
	e.Err = fmt.Errorf("lookup: %w", code)
	if !strings.Contains(e.Error(), e.Err.Error()) || e.Unwrap() != e.Err {
		t.Fatalf("lost wrapped cause in %q", e.Error())
	}
}

func TestOpErrorJSON(t *testing.T) {
	testfs.CheckDiagnosticJSON(t, gofs.OpError{}, map[string]any{"Effect": float64(gofs.EffectUnknown)})
	cause := errors.Join(errors.New("first"), errors.New("second"))
	e := &gofs.OpError{
		Op: "Rename", Stage: "publish", Path: gofs.MustPath("/\xff"),
		NewPath: gofs.MustPath("/%FF"), Component: gofs.Root(),
		Code: gofs.ErrPermission, Effect: gofs.EffectPartial, Err: cause,
	}
	want := map[string]any{
		"Op": "Rename", "Stage": "publish", "Path": "/%FF", "NewPath": "/%25FF", "Component": "/",
		"Code": gofs.ErrPermission.Error(), "Effect": float64(gofs.EffectPartial), "Err": cause.Error(),
	}
	testfs.CheckDiagnosticJSON(t, e, want)
	testfs.CheckDiagnosticJSON(t, *e, want)
	testfs.CheckClass(t, e, gofs.ErrPermission, gofs.EffectPartial)
	if e.Unwrap() != cause {
		t.Fatal("encoding changed the cause")
	}
}

func TestMemoryCanceledLookup(t *testing.T) {
	v := mem.NewMemory()
	defer v.Close()
	testfs.CheckCanceledLookup(t, v)
}

func FuzzOpError(f *testing.F) {
	for i := range coreCodes {
		f.Add(byte(i), byte(i%4), []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	}
	f.Add(byte(0), byte(0), []byte{8, 2}) // errors.Join discards a nil child.
	f.Add(byte(1), byte(1), []byte{3})    // Marshal a complete diagnostic.
	f.Add(byte(2), byte(2), []byte{10, 11})
	f.Fuzz(func(t *testing.T, selection, rawEffect byte, steps []byte) {
		code := coreCodes[int(selection)%len(coreCodes)]
		var err error = code
		want, effect := code, gofs.EffectNone
		// Keep the error tree small enough to format on failure.
		for i, step := range steps {
			if i == 32 {
				break
			}
			switch step % 12 {
			case 0:
				err = fmt.Errorf("trace: %w", err)
			case 1:
				err = errors.Join(err)
			case 2:
				want, effect = nil, gofs.EffectUnknown
				if err == nil {
					want, effect = code, gofs.EffectNone
				}
				err = errors.Join(err, code)
			case 3, 4:
				want = code
				if step%12 == 4 {
					want = nil
				}
				effect = gofs.Effect(rawEffect)
				p := gofs.MustPath(fmt.Sprintf("/%x", step))
				e := &gofs.OpError{Op: "move", Stage: "publish", Path: p, NewPath: gofs.Root(), Component: p,
					Code: want, Effect: effect, Err: err}
				if !strings.Contains(e.Error(), formatText(t, p.Display)) {
					t.Fatal("missing quoted operand")
				}
				if e.Is(code) != (want == code) || e.Unwrap() != err {
					t.Fatal("lost boundary information")
				}
				err = e
				if effect > gofs.EffectApplied {
					want, effect = nil, gofs.EffectUnknown
				}
			case 5:
				err = &gofs.OpError{Code: extensionError{[]byte{}}, Err: err}
				want, effect = nil, gofs.EffectUnknown
			case 6:
				err = lookalike{code}
				want, effect = nil, gofs.EffectUnknown
			case 7:
				var absent *gofs.OpError
				if absent.Unwrap() != nil || absent.Is(code) || absent.Error() == "" {
					t.Fatal("invalid nil receiver")
				}
				err = absent
				want, effect = nil, gofs.EffectUnknown
			case 8:
				err = nil
				want, effect = nil, gofs.EffectUnknown
			case 9:
				err = &gofs.OpError{}
				if err.Error() == "" {
					t.Fatal("missing diagnostic")
				}
				want, effect = nil, gofs.EffectUnknown
			case 10:
				// The second array element makes this particular code unsafe to compare.
				err = &gofs.OpError{Code: extensionError{[2]any{code, steps}}, Effect: gofs.EffectNone}
				want, effect = nil, gofs.EffectUnknown
			case 11:
				want, effect = zeroSizeArrayError{}, gofs.EffectNone
				err = &gofs.OpError{Code: want, Effect: effect}
			}
			testfs.CheckClass(t, err, want, effect)
		}
		if e, ok := err.(*gofs.OpError); ok {
			if _, err := json.Marshal(e); err != nil {
				t.Fatal(err)
			}
		}
	})
}
