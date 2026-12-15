package gofs

import (
	"strings"
	"time"
)

// ConformanceScenarios selects independent workloads for [RunConformance].
// Each selection requires Writable and the listed profile flags. A missing
// prerequisite fails the selected case. The zero value runs only core cases.
// The workloads imitate access patterns using synthetic data and gofs calls.
type ConformanceScenarios struct {
	Git         bool // Exclusive, Mkdir, Rename, Remove
	Database    bool // Exclusive, Size, Resize, Remove
	Rsync       bool // Exclusive, Rename, Remove, SetModTime. Also checks modes with Chmod.
	LogRotation bool // Append, Coherent, Rename
}

func (c *conformance) createFile(v FS, p Path, data string) {
	f, finish := c.open(v, p, OpenOptions{Write: true, Create: true, Exclusive: true})
	c.write(f, []byte(data))
	finish()
}

func (c *conformance) readFile(v FS, p Path, limit int) string {
	f, finish := c.open(v, p, OpenOptions{RegularOnly: true})
	data := c.readAll(f, limit)
	finish()
	return string(data)
}

// Publish two loose objects and move the branch by renaming its lock file.
// A competing updater cannot acquire the lock, even through another view.
func (c *conformance) git() {
	p := c.profile
	c.require(p.Writable && p.Exclusive && p.Mkdir && p.Rename && p.Remove,
		"git requires Writable, Exclusive, Mkdir, Rename and Remove")
	v, ctx := c.root, c.ctx
	for _, name := range []string{"/.git", "/.git/objects", "/.git/objects/ab", "/.git/refs", "/.git/refs/heads"} {
		c.result("Mkdir "+name, v.Mkdir(ctx, MustPath(name), CreateSecurity{}), nil)
	}
	const head = "ref: refs/heads/main\n"
	const oldID = "ab01234567890123456789012345678901234567"
	const newID = "ab98765432109876543210987654321098765432"
	c.createFile(v, MustPath("/.git/HEAD"), head)
	for _, id := range []string{oldID, newID} {
		temp := MustPath("/.git/objects/ab/tmp_obj")
		object := MustPath("/.git/objects/ab/" + id[2:])
		c.createFile(v, temp, "commit "+id)
		c.result("install object", v.Rename(ctx, temp, object, RenameOptions{}), nil)
		c.missing(v, temp)
	}

	branch := MustPath("/.git/refs/heads/main")
	lock := MustPath("/.git/refs/heads/main.lock")
	c.createFile(v, branch, oldID+"\n")
	c.createFile(v, lock, "aborted\n")
	c.result("abort ref update", v.Remove(ctx, lock), nil)
	c.contents(v, branch, oldID+"\n")

	git, err := v.Sub(ctx, MustPath("/.git"))
	c.acquire("Sub .git", git, err, nil)
	old, closeOld := c.open(v, branch, OpenOptions{})
	c.createFile(v, lock, newID+"\n")
	opts := OpenOptions{Write: true, Create: true, Exclusive: true}
	other, err := git.Open(ctx, MustPath("/refs/heads/main.lock"), opts)
	c.acquire("competing ref lock", other, err, ErrExist)
	c.contents(v, lock, newID+"\n")
	c.contents(v, branch, oldID+"\n")
	if p.NoOpenReplace {
		// Some providers report access denied instead of a sharing
		// violation. Either refusal must leave both files intact.
		refInfo := c.stat(v, branch, KindFile, int64(len(oldID)+1))
		lockInfo := c.stat(v, lock, KindFile, int64(len(newID)+1))
		err := v.Rename(ctx, lock, branch, RenameOptions{Replace: true})
		code, effect := Classify(err)
		c.require(err != nil && (code == nil || code == ErrPermission) && effect == EffectNone,
			"replace open ref: got %v (%v, %v), want refusal without changes", err, code, effect)
		c.unchanged(refInfo, c.stat(v, branch, KindFile, int64(len(oldID)+1)))
		c.unchanged(lockInfo, c.stat(v, lock, KindFile, int64(len(newID)+1)))
		c.contents(v, branch, oldID+"\n")
		c.contents(v, lock, newID+"\n")
		c.remaining(old, oldID+"\n")
		closeOld()
	}
	c.result("publish ref", v.Rename(ctx, lock, branch, RenameOptions{Replace: true}), nil)
	c.missing(v, lock)
	if !p.NoOpenReplace {
		c.remaining(old, oldID+"\n")
		closeOld()
	}
	c.contents(git, MustPath("/HEAD"), head)
	c.contents(git, MustPath("/refs/heads/main"), newID+"\n")
	for _, id := range []string{oldID, newID} {
		c.contents(git, MustPath("/objects/ab/"+id[2:]), "commit "+id)
	}
}

// Use the shared read/write cursor to reach the second page. Short reads
// are legal. A complete first page must still leave the second page to read.
func (c *conformance) openDatabase(path Path, header string) (File, func()) {
	f, finish := c.open(c.root, path, OpenOptions{Read: true, Write: true})
	buf := make([]byte, len(header))
	for offset := 0; offset < len(buf); {
		n, err := c.read(f, buf[offset:])
		c.result("read database header", err, nil)
		offset += n
	}
	c.require(string(buf) == header, "database header changed")
	return f, finish
}

// Model a rollback journal containing the original second page. Reopen
// after an interrupted update, recover the page and length, then commit
// another update by deleting the journal.
func (c *conformance) database() {
	p := c.profile
	c.require(p.Writable && p.Exclusive && p.Size && p.Resize && p.Remove,
		"database requires Writable, Exclusive, Size, Resize and Remove")
	v, ctx := c.root, c.ctx
	db, journal := MustPath("/dir/data.db"), MustPath("/dir/data.db-journal")
	const page = 4096
	header := strings.Repeat("H", page)
	original := strings.Repeat("A", page)
	updated := strings.Repeat("B", page)
	extra := strings.Repeat("C", page)
	c.createFile(v, db, header+original)

	reader, closeReader := c.openDatabase(db, header)
	before := c.readAll(reader, page)
	closeReader()
	c.require(string(before) == original, "wrong page before transaction")
	c.createFile(v, journal, string(before))
	writer, closeWriter := c.openDatabase(db, header)
	c.write(writer, []byte(updated))
	c.write(writer, []byte(extra))
	c.size(writer, 3*page)
	closeWriter()
	c.require(c.readFile(v, db, 3*page) == header+updated+extra, "unexpected pages before rollback")

	saved := c.readFile(v, journal, page)
	c.require(saved == original, "rollback journal lost the original page")
	recovery, closeRecovery := c.openDatabase(db, header)
	c.size(recovery, 3*page)
	c.write(recovery, []byte(saved))
	c.result("restore database length", recovery.Truncate(ctx, 2*page), nil)
	c.size(recovery, 2*page)
	closeRecovery()
	c.require(c.readFile(v, db, 2*page) == header+original, "rollback failed to restore original pages")
	c.result("finish rollback", v.Remove(ctx, journal), nil)

	c.createFile(v, journal, saved)
	writer, closeWriter = c.openDatabase(db, header)
	c.write(writer, []byte(updated))
	closeWriter()
	c.require(c.readFile(v, journal, page) == original, "commit journal lost the original page")
	c.result("commit", v.Remove(ctx, journal), nil)
	c.missing(v, journal)
	c.require(c.readFile(v, db, 2*page) == header+updated, "unexpected pages after commit")
}

// A tailer at EOF and a writer keep the rotated object until they reopen.
func (c *conformance) logRotation() {
	p := c.profile
	c.require(p.Writable && p.Append && p.Coherent && p.Rename,
		"log rotation requires Writable, Append, Coherent and Rename")
	v := c.root
	active, rotated := MustPath("/dir/app.log"), MustPath("/dir/app.log.1")
	opts := OpenOptions{Write: true, Create: true, Append: true, Coherent: true}
	writer, closeWriter := c.open(v, active, opts)
	tail, closeTail := c.open(v, active, OpenOptions{Coherent: true})
	c.write(writer, []byte("start\n"))
	c.remaining(tail, "start\n")
	c.result("rotate log", v.Rename(c.ctx, active, rotated, RenameOptions{}), nil)
	c.missing(v, active)
	next, closeNext := c.open(v, active, opts)
	c.write(next, []byte("reopened\n"))
	c.write(writer, []byte("late\n"))
	c.remaining(tail, "late\n")
	closeTail()
	closeWriter()
	closeNext()
	c.contents(v, active, "reopened\n")
	c.contents(v, rotated, "start\nlate\n")
}

// Scan an unchanged directory before staging any files. Check every name
// against the fixture before using it as a path component.
func (c *conformance) scanFiles(v FS, want map[string]string) map[string]string {
	d, err := v.OpenDir(c.ctx, Root())
	finish := c.acquire("open mirror directory", d, err, nil)
	entries := c.drain(d, 2, len(want))
	finish()
	files := make(map[string]string)
	for _, entry := range entries {
		name := entry.Name.String()
		data, ok := want[name]
		_, seen := files[name]
		c.require(ok && !seen, "unexpected or repeated mirror entry %q", name)
		c.metadata(name, entry.Info, KindFile, int64(len(data)))
		files[name] = c.readFile(v, MustPath("/"+name), len(data))
		c.require(files[name] == data, "mirror entry %q contains %q, want %q", name, files[name], data)
	}
	c.require(len(files) == len(want), "mirror entries %v, want %v", files, want)
	return files
}

func (c *conformance) stageFile(src, dst FS, name, data string) {
	path, temp := MustPath("/"+name), MustPath("/."+name+".tmp")
	info := c.stat(src, path, KindFile, int64(len(data)))
	c.createFile(dst, temp, data)
	if c.profile.Chmod && info.ModeKnown {
		c.result("copy mode", dst.Chmod(c.ctx, temp, info.Mode.Perm()), nil)
	}
	if info.ModTimeKnown {
		c.result("copy timestamp", dst.SetModTime(c.ctx, temp, info.ModTime), nil)
	}
	c.result("install "+name, dst.Rename(c.ctx, temp, path, RenameOptions{Replace: true}), nil)
	c.missing(dst, temp)
}

// Mirror a flat directory with one update, one addition, one unchanged
// file and one deletion. Stage beside the destination and carry the
// source timestamp and any supported permissions through rename.
func (c *conformance) rsync() {
	p := c.profile
	c.require(p.Writable && p.Exclusive && p.Rename && p.Remove && p.SetModTime,
		"rsync requires Writable, Exclusive, Rename, Remove and SetModTime")
	ctx := c.ctx
	src, err := c.root.Sub(ctx, MustPath("/dir"))
	c.acquire("Sub source", src, err, nil)
	dst, err := c.root.Sub(ctx, MustPath("/empty"))
	c.acquire("Sub destination", dst, err, nil)

	source := map[string]string{"inner": "inside", "tool": "#!/bin/sh\nexit 0\n", "same": "keep"}
	destination := map[string]string{"inner": "old and longer", "stale": "remove", "same": "keep"}
	c.createFile(src, MustPath("/tool"), source["tool"])
	c.createFile(src, MustPath("/same"), source["same"])
	for name, data := range destination {
		c.createFile(dst, MustPath("/"+name), data)
	}
	stamp := time.Unix(1600000000, 0)
	toolPath := MustPath("/tool")
	if p.Chmod {
		c.result("mark executable", src.Chmod(ctx, toolPath, 0750), nil)
	}
	c.result("date tool", src.SetModTime(ctx, toolPath, stamp), nil)
	old := c.scanFiles(dst, destination)
	current := c.scanFiles(src, source)
	for name, data := range current {
		if previous, exists := old[name]; !exists || previous != data {
			c.stageFile(src, dst, name, data)
		}
	}
	for name := range old {
		if _, keep := current[name]; !keep {
			c.result("prune "+name, dst.Remove(ctx, MustPath("/"+name)), nil)
		}
	}
	c.scanFiles(dst, source)
	c.scanFiles(src, source)
	tool := c.stat(dst, toolPath, KindFile, int64(len(source["tool"])))
	c.require(tool.ModTimeKnown && tool.ModTime.Equal(stamp), "tool timestamp lost during transfer: %+v", tool)
	if p.Chmod {
		c.require(tool.ModeKnown && tool.Mode.Perm() == 0750, "executable mode lost during transfer: %+v", tool)
	}
}
