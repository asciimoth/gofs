package gofs_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/asciimoth/gofs"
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
	v := gofs.NewMemory()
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
