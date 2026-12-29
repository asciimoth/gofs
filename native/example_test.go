package native_test

import (
	"fmt"
	"path/filepath"

	"github.com/asciimoth/gofs/native"
)

func ExampleFromHostPath() {
	// The filename is literal. Neither "reports" nor the file has to exist.
	p, err := native.FromHostPath("./reports/../$HOME.txt")
	if err != nil {
		panic(err)
	}
	filename, err := native.ToHostPath(p)
	if err != nil {
		panic(err)
	}
	fmt.Println(filepath.IsAbs(filename), filepath.Base(filename))
	// Output: true $HOME.txt
}
