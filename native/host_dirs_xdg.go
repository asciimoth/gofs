//go:build !windows

package native

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/asciimoth/gofs"
)

const (
	desktopFolder   = "XDG_DESKTOP_DIR"
	documentsFolder = "XDG_DOCUMENTS_DIR"
	downloadsFolder = "XDG_DOWNLOAD_DIR"

	maxUserDirsSize = 1 << 20
)

func userFolder(key, fallback string) (gofs.Path, error) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		return underHome(fallback)
	}
	if dir := os.Getenv(key); filepath.IsAbs(dir) {
		return FromHostPath(dir)
	}

	config, err := UserConfigDir()
	if err != nil {
		return gofs.Path{}, err
	}
	file := filepath.Join(config.String(), "user-dirs.dirs")
	f, err := os.OpenFile(file, os.O_RDONLY|userDirsOpenFlags, 0)
	if errors.Is(err, os.ErrNotExist) {
		return underHome(fallback)
	}
	if err != nil {
		return gofs.Path{}, err
	}
	dir, err := readXDGUserDir(f, file, key)
	if err != nil {
		return gofs.Path{}, err
	}
	if dir == "" {
		return underHome(fallback)
	}
	if dir == "$HOME" {
		return UserHomeDir()
	}
	if suffix, ok := strings.CutPrefix(dir, "$HOME/"); ok {
		return underHome(suffix)
	}
	return FromHostPath(dir)
}

// Take ownership of f. Only a successful read and close can select a
// setting or establish that the key is absent.
func readXDGUserDir(f fs.File, file, key string) (dir string, err error) {
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			dir, err = "", errors.Join(err, closeErr)
		}
	}()

	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", &os.PathError{Op: "read", Path: file, Err: errors.New("expected a regular file")}
	}
	return parseXDGUserDir(f, info.Size(), file, key)
}

func userDirsTooLarge(file string) error {
	return &os.PathError{Op: "read", Path: file, Err: errors.New("configuration exceeds 1 MiB")}
}

func parseXDGUserDir(r io.Reader, size int64, file, key string) (string, error) {
	if size > maxUserDirsSize {
		return "", userDirsTooLarge(file)
	}
	// Leave room for ReadFrom's EOF check. Still bound the actual read
	// in case the file grows or reports a size of zero.
	var buf bytes.Buffer
	if size > 0 {
		buf.Grow(int(size) + bytes.MinRead)
	}
	n, err := buf.ReadFrom(io.LimitReader(r, maxUserDirsSize+1))
	if err != nil {
		return "", err
	}
	if n > maxUserDirsSize {
		return "", userDirsTooLarge(file)
	}
	if n < size {
		// A truncated tail could have overridden an earlier assignment.
		return "", &os.PathError{Op: "read", Path: file, Err: io.ErrUnexpectedEOF}
	}

	// Search backwards for the last valid assignment. Only space and tab
	// separate tokens, and the final line need not end with a newline.
	data := buf.Bytes()
	for end := len(data); end > 0; {
		prev := bytes.LastIndexByte(data[:end], '\n')
		line := bytes.TrimSuffix(data[prev+1:end], []byte("\r"))
		end = prev
		k, v, ok := bytes.Cut(line, []byte("="))
		if !ok || string(bytes.Trim(k, " \t")) != key {
			continue
		}
		if value, ok := xdgUserDirValue(bytes.TrimLeft(v, " \t")); ok {
			return value, nil
		}
	}
	return "", nil
}

// Accept the quoted absolute and home-relative forms of user-dirs.dirs.
// Decode escapes in the private line buffer, copying only the selected value.
func xdgUserDirValue(s []byte) (string, bool) {
	if !bytes.HasPrefix(s, []byte(`"/`)) && !bytes.HasPrefix(s, []byte(`"$HOME/`)) &&
		!bytes.HasPrefix(s, []byte(`"$HOME"`)) {
		return "", false
	}
	value := s[:0]
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case 0:
			return "", false
		case '"':
			tail := bytes.TrimLeft(s[i+1:], " \t")
			if len(tail) != 0 && tail[0] != '#' {
				return "", false
			}
			return string(value), true
		case '\\':
			i++
			if i == len(s) || s[i] == 0 {
				return "", false
			}
		}
		value = append(value, s[i])
	}
	return "", false
}
