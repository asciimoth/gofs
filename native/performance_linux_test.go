package native_test

import (
	"context"
	"io"
	"os"
	"strconv"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/native"
)

func BenchmarkLocalReadDir(b *testing.B) {
	const count = 1024
	dir := b.TempDir()
	for i := range count {
		if err := os.WriteFile(dir+"/"+strconv.Itoa(i), nil, 0600); err != nil {
			b.Fatal(err)
		}
	}
	v, err := native.OpenLocal(dir, native.LocalOptions{})
	if err != nil {
		b.Fatal(err)
	}
	defer v.Close()
	ctx := context.Background()
	for _, limit := range []int{0, 128, 1} {
		b.Run(strconv.Itoa(limit), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				d, err := v.OpenDir(ctx, gofs.Root())
				if err != nil {
					b.Fatal(err)
				}
				n := 0
				for {
					entries, err := d.ReadDir(ctx, limit)
					if err == io.EOF && limit > 0 {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
					n += len(entries)
					if limit == 0 {
						break
					}
				}
				if err := d.Close(); err != nil || n != count {
					b.Fatal(n, err)
				}
			}
		})
	}
}
