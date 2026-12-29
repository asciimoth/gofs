package gofs_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/mem"
)

var marshaledText []byte

func BenchmarkPathText(b *testing.B) {
	for _, tc := range []struct{ name, component string }{
		{"plain", "documents"},
		{"escaped", "a b%\xff"},
	} {
		p := gofs.MustPath(strings.Repeat("/"+tc.component, 16))
		text, err := p.MarshalText()
		if err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name+"/marshal", func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				var err error
				marshaledText, err = p.MarshalText()
				if err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(tc.name+"/unmarshal", func(b *testing.B) {
			b.ReportAllocs()
			var decoded gofs.Path
			for i := 0; i < b.N; i++ {
				if err := decoded.UnmarshalText(text); err != nil || decoded != p {
					b.Fatal(decoded, err)
				}
			}
		})
		data, err := json.Marshal(p)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name+"/json", func(b *testing.B) {
			b.ReportAllocs()
			var decoded gofs.Path
			for i := 0; i < b.N; i++ {
				if err := json.Unmarshal(data, &decoded); err != nil || decoded != p {
					b.Fatal(decoded, err)
				}
			}
		})
	}
}

func BenchmarkMemoryRegrow(b *testing.B) {
	const size = 1 << 20
	ctx := context.Background()
	v := mem.NewMemory()
	defer v.Close()
	p := gofs.MustPath("/file")
	data := make([]byte, size)
	b.ReportAllocs()
	b.SetBytes(size)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		f, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Create: true})
		if err != nil {
			b.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			b.Fatal(err)
		}
		peer, err := v.Open(ctx, p, gofs.OpenOptions{Write: true, Truncate: true})
		if err != nil {
			b.Fatal(err)
		}
		if err := peer.Close(); err != nil {
			b.Fatal(err)
		}
		if _, err := f.Write(data[:1]); err != nil {
			b.Fatal(err)
		}
		if err := f.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkMemorySequentialWrite(b *testing.B) {
	const size = 1 << 20
	for _, chunk := range []int{1024, 32 << 10, size} {
		b.Run(strconv.Itoa(chunk), func(b *testing.B) {
			ctx := context.Background()
			v := mem.NewMemory()
			defer v.Close()
			path := gofs.MustPath("/file")
			data := make([]byte, chunk)
			b.ReportAllocs()
			b.SetBytes(size)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				f, err := v.Open(ctx, path, gofs.OpenOptions{Write: true, Create: true, Truncate: true})
				if err != nil {
					b.Fatal(err)
				}
				for written := 0; written < size; written += chunk {
					if n, err := f.Write(data); err != nil || n != chunk {
						b.Fatal(n, err)
					}
				}
				if err := f.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkMemorySnapshot(b *testing.B) {
	ctx := context.Background()
	for _, count := range []int{1, 16, 1024, 8192} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			v := mem.NewMemory()
			defer v.Close()
			for i := range count {
				f, err := v.Open(ctx, gofs.MustPath(fmt.Sprintf("/file-%08d", i)), gofs.OpenOptions{Create: true})
				if err != nil {
					b.Fatal(err)
				}
				if err := f.Close(); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				d, err := v.OpenDir(ctx, gofs.Root())
				if err != nil {
					b.Fatal(err)
				}
				entries, err := d.ReadDir(ctx, 0)
				if err != nil || len(entries) != count {
					b.Fatal(len(entries), err)
				}
				if err := d.Close(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkMemoryOpenExisting(b *testing.B) {
	ctx := context.Background()
	v := mem.NewMemory()
	defer v.Close()
	path := gofs.MustPath("/file")
	f, err := v.Open(ctx, path, gofs.OpenOptions{Create: true})
	if err != nil {
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	for _, opts := range []struct {
		name string
		gofs.OpenOptions
	}{
		{"Read", gofs.OpenOptions{}},
		{"Create", gofs.OpenOptions{Write: true, Create: true}},
	} {
		b.Run(opts.name, func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					f, err := v.Open(ctx, path, opts.OpenOptions)
					if err != nil {
						b.Error(err)
						return
					}
					if err := f.Close(); err != nil {
						b.Error(err)
						return
					}
				}
			})
		})
	}
}

func BenchmarkMemoryCreate(b *testing.B) {
	ctx := context.Background()
	const count = 256
	paths := make([]gofs.Path, count)
	for i := range paths {
		paths[i] = gofs.MustPath("/" + strconv.Itoa(i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v := mem.NewMemory()
		for _, path := range paths {
			f, err := v.Open(ctx, path, gofs.OpenOptions{Create: true})
			if err != nil {
				b.Fatal(err)
			}
			if err := f.Close(); err != nil {
				b.Fatal(err)
			}
		}
		if err := v.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
