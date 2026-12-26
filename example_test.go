package gofs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/asciimoth/gofs"
)

func ExampleFromHostPath() {
	// The filename is literal. Neither "reports" nor the file has to exist.
	p, err := gofs.FromHostPath("./reports/../$HOME.txt")
	if err != nil {
		panic(err)
	}
	filename, err := gofs.ToHostPath(p)
	if err != nil {
		panic(err)
	}
	fmt.Println(filepath.IsAbs(filename), filepath.Base(filename))
	// Output: true $HOME.txt
}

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

func ExampleFS_Rename() {
	ctx := context.Background()
	root := gofs.NewMemory()
	defer func() {
		if err := root.Close(); err != nil {
			panic(err)
		}
	}()
	if err := root.Mkdir(ctx, gofs.MustPath("/archive"), gofs.CreateSecurity{}); err != nil {
		panic(err)
	}
	active := gofs.MustPath("/app.log")
	archived := gofs.MustPath("/archive/app.log")
	log, err := root.Open(ctx, active, gofs.OpenOptions{Write: true, Create: true})
	if err != nil {
		panic(err)
	}
	// The default policy refuses to overwrite an existing archive.
	if err := root.Rename(ctx, active, archived, gofs.RenameOptions{}); err != nil {
		panic(errors.Join(err, log.Close()))
	}
	// Writes through the original handle still reach the moved file.
	_, err = io.WriteString(log, "last line\n")
	if err := errors.Join(err, log.Close()); err != nil {
		panic(err)
	}
	info, err := root.Lstat(ctx, archived)
	if err != nil {
		panic(err)
	}
	fmt.Println(archived, info.Size)
	// Output: /archive/app.log 10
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

func ExamplePath_Translate() {
	// Keep each view's root in the top-level view. The docs view was
	// opened with projects.Sub(ctx, gofs.MustPath("/app/docs")).
	projectsRoot := gofs.MustPath("/projects")
	docsRoot, err := gofs.MustPath("/app/docs").InParentView(projectsRoot)
	if err != nil {
		panic(err)
	}
	fmt.Println(docsRoot)

	for _, name := range []string{"/app/docs/guide.txt", "/app/main.go"} {
		p := gofs.MustPath(name)
		inDocs, ok, err := p.Translate(projectsRoot, docsRoot)
		if err != nil {
			panic(err)
		}
		if ok {
			fmt.Println(p, "maps to", inDocs)
		} else {
			fmt.Println(p, "is outside docs")
		}
	}
	// Output:
	// /projects/app/docs
	// /app/docs/guide.txt maps to /guide.txt
	// /app/main.go is outside docs
}
