package mem_test

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/mem"
)

func ExampleNewMemory() {
	ctx := context.Background()
	root := mem.NewMemory()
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
