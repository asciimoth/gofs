package gofs_test

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/asciimoth/gofs"
)

func ExampleNewMemory() {
	ctx := context.Background()
	root := gofs.NewMemory()
	path := gofs.MustPath("/message.txt")

	writer, err := root.Open(ctx, path, gofs.OpenOptions{Write: true, Create: true})
	if err != nil {
		panic(err)
	}
	_, err = io.WriteString(writer, "hello")
	if err := errors.Join(err, writer.Close()); err != nil {
		panic(err)
	}

	reader, err := root.Open(ctx, path, gofs.OpenOptions{})
	if err != nil {
		panic(err)
	}
	// The open file remains usable after its view closes.
	if err := root.Close(); err != nil {
		panic(err)
	}
	data, err := io.ReadAll(reader)
	if err := errors.Join(err, reader.Close()); err != nil {
		panic(err)
	}
	fmt.Println(string(data))
	// Output: hello
}

func ExampleDir_ReadDir() {
	ctx := context.Background()
	root := gofs.NewMemory()
	for _, name := range []string{"c", "a", "b"} {
		f, err := root.Open(ctx, gofs.MustPath("/"+name), gofs.OpenOptions{Create: true})
		if err != nil {
			panic(err)
		}
		if err := f.Close(); err != nil {
			panic(err)
		}
	}
	d, err := root.OpenDir(ctx, gofs.Root())
	if err != nil {
		panic(err)
	}
	if err := root.Close(); err != nil {
		panic(err)
	}

	// Memory enumerates in byte order. Other backends can differ.
	for {
		entries, err := d.ReadDir(ctx, 2)
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(errors.Join(err, d.Close()))
		}
		for _, entry := range entries {
			fmt.Println(entry.Name)
		}
	}
	if err := d.Close(); err != nil {
		panic(err)
	}
	// Output:
	// a
	// b
	// c
}
