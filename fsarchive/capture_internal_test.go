package fsarchive

import (
	"bytes"
	"context"
	"testing"
)

// Check the published defaults without allocating an image large enough
// to exhaust each one. Public tests exercise the boundaries at small limits.
func TestDefaultLimits(t *testing.T) {
	want := Limits{
		MaxInputBytes: 64 << 20, MaxSpoolBytes: 256 << 20,
		MaxRecords: 100000, MaxNodes: 200000,
		MaxNameBytes: 16 << 20, MaxMetadataBytes: 64 << 20,
		MaxDepth: 256, MaxLinkBytes: 64 << 10,
		MaxMemberBytes: 256 << 20, MaxTotalBytes: 1 << 30,
		MaxDecoders: 64,
	}
	if got := defaults(Limits{}); got != want {
		t.Fatalf("default limits = %+v, want %+v", got, want)
	}
}

// The codec alternates byte reads and bulk reads. They must consume
// one shared allowance before the next cancellation check.
func TestCompressedInputBoundary(t *testing.T) {
	const size = 32 << 10
	for _, single := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		src := captureInput{ctx: ctx, left: chunk}
		src.Reset(bytes.Repeat([]byte{'x'}, size+1))
		_, err := src.ReadByte()
		defer cancel()
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, size)
		if n, err := src.Read(buf); n != size-1 || err != nil {
			t.Fatalf("read across chunk boundary: %d, %v", n, err)
		}
		cancel()
		if single {
			_, err = src.ReadByte()
		} else {
			var n int
			n, err = src.Read(buf)
			if n != 0 {
				t.Fatalf("read %d bytes after cancellation", n)
			}
		}
		if err != context.Canceled || src.Len() != 1 {
			t.Fatalf("remaining %d, error %v", src.Len(), err)
		}
	}
}
