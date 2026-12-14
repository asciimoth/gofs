package gofs_test

import (
	"testing"

	"github.com/asciimoth/gofs"
)

// All handles in the database scenario share the injection point. Corrupt
// just one write, even when the same page is written again during recovery.
type databaseWrite struct {
	gofs.File
	remaining *int
	offset    uint16
	delta     byte
}

func (f databaseWrite) Write(p []byte) (int, error) {
	if *f.remaining == 0 && len(p) > 0 {
		p = append([]byte(nil), p...)
		p[int(f.offset)%len(p)] += f.delta
	}
	*f.remaining--
	return f.File.Write(p)
}

func FuzzConformanceDatabase(f *testing.F) {
	const page = 4096
	stages := []string{
		"database header changed",
		"rollback journal lost the original page",
		"unexpected pages before rollback",
		"unexpected pages before rollback",
		"rollback failed to restore original pages",
		"commit journal lost the original page",
		"unexpected pages after commit",
	}
	for i := range stages {
		f.Add(byte(i), uint16(0), false)
		f.Add(byte(i), uint16(page-1), true)
	}
	f.Add(byte(0), uint16(page), false)
	f.Add(byte(0), uint16(2*page-1), true)
	f.Fuzz(func(t *testing.T, stage byte, offset uint16, decrease bool) {
		index := int(stage) % len(stages)
		want := stages[index]
		if index == 0 && offset%(2*page) >= page {
			want = "wrong page before transaction"
		}
		delta := byte(1)
		if decrease {
			delta = 255
		}
		remaining := index
		fault := conformanceFault{"database", "scenario/database", want, func(file gofs.File) gofs.File {
			return databaseWrite{file, &remaining, offset, delta}
		}}
		fault.check(t)
	})
}
