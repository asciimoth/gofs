package fsarchive_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/fsarchive"
)

func ExampleOpen() {
	ctx := context.Background()
	src, err := os.Open("testdata/tree.zip")
	if err != nil {
		panic(err)
	}
	limits := fsarchive.Limits{MaxInputBytes: 1 << 20, MaxMemberBytes: 1 << 20}
	root, err := fsarchive.Open(ctx, src, fsarchive.ZIP, limits)
	// The image owns its bytes from here on.
	if err := errors.Join(err, src.Close()); err != nil {
		panic(err)
	}

	f, err := root.Open(ctx, gofs.MustPath("/docs/readme"), gofs.OpenOptions{})
	if err := errors.Join(err, root.Close()); err != nil {
		panic(err)
	}
	// Read through EOF to verify the Deflate stream before using its data.
	data, err := io.ReadAll(f)
	if err := errors.Join(err, f.Close()); err != nil {
		panic(err)
	}
	fmt.Println(len(data))
	// Output: 40000
}
