package testfs

import (
	"context"
	"errors"
	"io"

	"github.com/asciimoth/gofs"
)

// ConformanceMemory builds the standard conformance fixture.
func ConformanceMemory(view gofs.FS, links bool) gofs.FS {
	ctx := context.Background()
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	for _, p := range []string{"/empty", "/dir"} {
		must(view.Mkdir(ctx, gofs.MustPath(p), gofs.CreateSecurity{}))
	}
	for p, data := range map[string]string{"/file": "abcde", "/dir/inner": "inside"} {
		f, err := view.Open(ctx, gofs.MustPath(p), gofs.OpenOptions{Create: true, Write: true})
		must(err)
		_, err = io.WriteString(f, data)
		must(errors.Join(err, f.Close()))
	}
	if links {
		for p, target := range map[string]string{"/link": "dir", "/dangling": "missing"} {
			must(view.CreateSymlink(ctx, gofs.MustPath(p), gofs.NewLinkTarget(target), gofs.SymlinkOptions{}))
		}
	}
	return view
}
