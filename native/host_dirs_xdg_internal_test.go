//go:build !windows && !darwin

package native

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
)

type xdgCloseFailure struct {
	fs.File
	err error
}

func (f xdgCloseFailure) Close() error {
	return errors.Join(f.File.Close(), f.err)
}

func TestXDGCloseFailureDiscardsSettings(t *testing.T) {
	const file = "user-dirs.dirs"
	closeErr := errors.New("close failed")
	for _, contents := range []string{`XDG_DESKTOP_DIR="/custom"`, "", strings.Repeat("x", maxUserDirsSize+1)} {
		config := fstest.MapFS{file: {Data: []byte(contents)}}
		f, err := config.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		dir, err := readXDGUserDir(xdgCloseFailure{f, closeErr}, file, desktopFolder)
		if dir != "" || !errors.Is(err, closeErr) {
			t.Fatalf("close failure after %d bytes = %q, %v", len(contents), dir, err)
		}
		var pathErr *os.PathError
		if len(contents) > maxUserDirsSize && !errors.As(err, &pathErr) {
			t.Fatalf("close failure hid the size error: %v", err)
		}
	}
}

func TestXDGReadFailureDiscardsSettings(t *testing.T) {
	// The missing tail could contain a later assignment for the same key.
	r := io.MultiReader(
		strings.NewReader("XDG_DESKTOP_DIR=\"/early\"\n"),
		iotest.ErrReader(io.ErrUnexpectedEOF),
	)
	dir, err := parseXDGUserDir(r, 0, "user-dirs.dirs", desktopFolder)
	if dir != "" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("partial configuration = %q, %v", dir, err)
	}
}

func TestXDGReadSizeChange(t *testing.T) {
	const file = "user-dirs.dirs"
	const first = "XDG_DESKTOP_DIR=\"/early\"\n"
	const full = first + "XDG_DESKTOP_DIR=\"/late\"\n"

	// EOF after a complete line can still mean the file was truncated.
	dir, err := parseXDGUserDir(strings.NewReader(first), int64(len(full)), file, desktopFolder)
	var pathErr *os.PathError
	if dir != "" || !errors.Is(err, io.ErrUnexpectedEOF) || !errors.As(err, &pathErr) || pathErr.Path != file {
		t.Fatalf("truncated configuration = %q, %v", dir, err)
	}

	// A larger file within the limit must be read through its last line.
	dir, err = parseXDGUserDir(strings.NewReader(full), int64(len(first)), file, desktopFolder)
	if err != nil || dir != "/late" {
		t.Fatalf("growing configuration = %q, %v", dir, err)
	}
}

func TestXDGReadLimitAfterGrowth(t *testing.T) {
	// Simulate a file that grew after Stat. Read just enough to detect
	// overflow, without accepting the setting or consuming the rest.
	const file = "user-dirs.dirs"
	contents := "XDG_DESKTOP_DIR=\"/early\"\n#" + strings.Repeat("x", maxUserDirsSize)
	r := strings.NewReader(contents)
	dir, err := parseXDGUserDir(r, 0, file, desktopFolder)
	var pathErr *os.PathError
	if dir != "" || !errors.As(err, &pathErr) || pathErr.Path != file {
		t.Fatalf("oversized configuration = %q, %v", dir, err)
	}
	if n := len(contents) - r.Len(); n != maxUserDirsSize+1 {
		t.Fatalf("read %d bytes, want %d", n, maxUserDirsSize+1)
	}
}

func FuzzXDGUserDir(f *testing.F) {
	for _, s := range []string{"", "Bureau privé", `a\b/"$HOME"/#`, "end\r", "raw\xff"} {
		f.Add(s)
	}
	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`)
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > maxUserDirsSize/4 || strings.ContainsAny(s, "\x00\n") {
			return // Cannot represent this value on a single bounded line.
		}
		// A later malformed assignment must leave the last valid one intact.
		contents := "XDG_DESKTOP_DIR=\"/old\"\n" +
			"XDG_DESKTOP_DIR=\"$HOME/" + escape.Replace(s) + "\" # comment\r\n" +
			"XDG_DESKTOP_DIR=\"/bad\\"
		got, err := parseXDGUserDir(strings.NewReader(contents), int64(len(contents)), "user-dirs.dirs", desktopFolder)
		if err != nil || got != "$HOME/"+s {
			t.Fatalf("directory %q decoded as %q, %v", s, got, err)
		}
	})
}
