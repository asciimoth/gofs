package gofs

import (
	"context"
	"io/fs"
	"time"
)

func (c *conformance) mutationError(supported bool) error {
	if !c.profile.Writable {
		return ErrPermission
	}
	if !supported {
		return ErrNotSupported
	}
	return nil
}

func (c *conformance) linkText(v FS, p Path, text string, want error) {
	got, err := v.Readlink(c.ctx, p)
	c.result("Readlink "+p.String(), err, want)
	c.require(got.String() == text, "Readlink(%q) = %q, want %q", p, got.String(), text)
}

func foreignOwner() OptionalPrincipal {
	return WithPrincipal(PrincipalID{Authority: "foreign", Scheme: "user", ID: "42"})
}

// Exercise the same validation on live and closed receivers. In particular,
// the second rename operand must be checked before looking up the first.
func (c *conformance) coreValidation() {
	v := c.root
	file, missing := MustPath("/file"), MustPath("/missing")
	c.linkText(v, Root(), "", ErrNotSymlink)
	c.linkText(v, file, "", ErrNotSymlink)
	c.linkText(v, missing, "", ErrNotExist)
	create := ErrExist
	if c.profile.Writable {
		c.rejectCore(c.canceled(), file, context.Canceled)
	} else {
		create = ErrPermission
	}
	c.result("Mkdir root", v.Mkdir(c.ctx, Root(), CreateSecurity{}), create)
	c.result("CreateSymlink root", v.CreateSymlink(c.ctx, Root(), NewLinkTarget("x"), SymlinkOptions{}), create)
	c.result("Remove root", v.Remove(c.ctx, Root()), ErrPermission)
	c.result("Rename root", v.Rename(c.ctx, Root(), missing, RenameOptions{}), ErrPermission)
	c.result("Rename to root", v.Rename(c.ctx, missing, Root(), RenameOptions{}), ErrPermission)
	for _, closed := range []bool{false, true} {
		if closed {
			c.contents(v, file, "abcde")
			c.missing(v, missing)
			c.closeRoot()
			c.rejectCore(c.ctx, file, ErrClosed)
		}
		c.rejectCore(nil, file, ErrInvalidOptions)
		c.rejectCore((*nilTestContext)(nil), file, ErrInvalidOptions)
		c.rejectCore(c.ctx, Path{}, ErrInvalidPath)
		c.result("Rename invalid destination", v.Rename(c.ctx, missing, Path{}, RenameOptions{}), ErrInvalidPath)
		bad := CreateSecurity{Access: OwnerOnly, Perm: WithMode(0010)}
		c.result("Mkdir invalid security", v.Mkdir(c.ctx, missing, bad), ErrInvalidOptions)
		c.result("CreateSymlink invalid security", v.CreateSymlink(c.ctx, missing, LinkTarget{}, SymlinkOptions{Security: bad}), ErrInvalidOptions)
		c.result("Chown absent", v.Chown(c.ctx, file, OptionalPrincipal{}, OptionalPrincipal{}), ErrInvalidOptions)
		malformed := WithPrincipal(PrincipalID{})
		c.result("Chown malformed owner", v.Chown(c.ctx, file, malformed, foreignOwner()), ErrInvalidOptions)
		c.result("Chown malformed group", v.Chown(c.ctx, file, foreignOwner(), malformed), ErrInvalidOptions)
	}
}

func (c *conformance) rejectCore(ctx context.Context, p Path, want error) {
	target, err := c.root.Readlink(ctx, p)
	c.result("Readlink", err, want)
	c.require(target == LinkTarget{}, "failed Readlink returned %q", target)
	c.rejectChanges(c.root, ctx, p, want)
}

func (c *conformance) rejectChanges(v FS, ctx context.Context, p Path, want error) {
	c.result("Mkdir", v.Mkdir(ctx, p, CreateSecurity{}), want)
	c.result("Remove", v.Remove(ctx, p), want)
	c.result("Rename", v.Rename(ctx, p, MustPath("/missing"), RenameOptions{}), want)
	c.result("CreateSymlink", v.CreateSymlink(ctx, p, NewLinkTarget("x"), SymlinkOptions{}), want)
	c.result("Chmod", v.Chmod(ctx, p, 0600), want)
	c.result("Chown", v.Chown(ctx, p, foreignOwner(), OptionalPrincipal{}), want)
	c.result("SetModTime", v.SetModTime(ctx, p, time.Time{}), want)
}

// A valid but unsupported creation policy is ignored on an existing file.
// The same nonexclusive request at a vacant slot must leave it vacant.
func (c *conformance) refusedFilePolicy(policy CreateSecurity) {
	v := c.root
	file, missing := MustPath("/file"), MustPath("/missing")
	opts := OpenOptions{Create: true, Security: policy}
	before := c.stat(v, file, KindFile, 5)
	f, closeFile := c.open(v, file, opts)
	c.remaining(f, "abcde")
	closeFile()
	c.unchanged(before, c.stat(v, file, KindFile, 5))
	c.contents(v, file, "abcde")
	for _, exclusive := range []bool{false, true} {
		if exclusive && !c.profile.Exclusive {
			continue
		}
		opts.Exclusive = exclusive
		if exclusive {
			f, err := v.Open(c.ctx, file, opts)
			c.acquire("occupied file with unsupported creation policy", f, err, ErrExist)
			c.unchanged(before, c.stat(v, file, KindFile, 5))
			c.contents(v, file, "abcde")
		}
		f, err := v.Open(c.ctx, missing, opts)
		c.acquire("unsupported file creation policy", f, err, ErrNotSupported)
		c.missing(v, missing)
	}
}

func (c *conformance) namespace() {
	v, ctx := c.root, c.ctx
	dir, child, moved := MustPath("/dir/private"), MustPath("/dir/private/child"), MustPath("/dir/private/moved")
	create, remove := c.mutationError(c.profile.Mkdir), c.mutationError(c.profile.Remove)
	if c.profile.Writable && c.profile.NoOwnerOnly {
		c.refusedFilePolicy(CreateSecurity{Access: OwnerOnly})
	}
	if c.profile.Writable && c.profile.NoExplicitMode {
		c.refusedFilePolicy(CreateSecurity{Perm: WithMode(0)})
	}
	if c.profile.Writable && c.profile.Mkdir {
		c.result("Mkdir foreign owner", v.Mkdir(ctx, dir, CreateSecurity{Owner: foreignOwner()}), ErrNotSupported)
		c.missing(v, dir)
		c.result("Mkdir foreign group", v.Mkdir(ctx, dir, CreateSecurity{Group: foreignOwner()}), ErrNotSupported)
		c.missing(v, dir)
	}
	policy := CreateSecurity{Access: OwnerOnly}
	if create == nil && c.profile.NoOwnerOnly {
		c.result("unsupported private creation", v.Mkdir(ctx, dir, policy), ErrNotSupported)
		c.missing(v, dir)
		policy = CreateSecurity{}
	}
	c.result("Mkdir /dir/private", v.Mkdir(ctx, dir, policy), create)
	if create != nil {
		c.missing(v, dir)
	} else {
		info := c.stat(v, dir, KindDirectory, 0)
		c.require(c.profile.NoOwnerOnly || !info.ModeKnown || info.Mode.Perm()&0077 == 0, "private directory permissions %v", info.Mode)
		c.result("Mkdir collision", v.Mkdir(ctx, dir, CreateSecurity{}), ErrExist)
		if c.profile.Rename {
			c.result("replace ancestor directory", v.Rename(ctx, dir, dir.Parent(), RenameOptions{Replace: true}), ErrNotEmpty)
			c.unchanged(info, c.stat(v, dir, KindDirectory, 0))
		}
		zero := MustPath("/empty/zero")
		modeErr := v.Mkdir(ctx, zero, CreateSecurity{Perm: WithMode(0)})
		if c.profile.NoExplicitMode {
			c.result("Mkdir mode zero", modeErr, ErrNotSupported)
			c.missing(v, zero)
		} else {
			c.result("Mkdir mode zero", modeErr, nil)
			info = c.stat(v, zero, KindDirectory, 0)
			c.require(!info.ModeKnown || info.Mode.Perm() == 0, "explicit mode zero gave %v", info.Mode)
		}
		f, closeFile := c.open(v, child, OpenOptions{Write: true, Create: true, Security: policy})
		c.write(f, []byte("private"))
		closeFile()
		before := c.stat(v, child, KindFile, 7)
		c.require(c.profile.NoOwnerOnly || !before.ModeKnown || before.Mode.Perm()&0077 == 0, "private file permissions %v", before.Mode)
		if c.profile.Remove {
			c.result("Remove nonempty", v.Remove(ctx, dir), ErrNotEmpty)
			c.contents(v, child, "private")
		}
		if c.profile.Rename {
			c.result("Rename child", v.Rename(ctx, child, moved, RenameOptions{}), nil)
			c.missing(v, child)
			child = moved
			c.unchanged(before, c.stat(v, child, KindFile, 7))
		}
		if c.profile.Remove {
			c.result("Remove child", v.Remove(ctx, child), nil)
			c.result("Remove directory", v.Remove(ctx, dir), nil)
			c.missing(v, dir)
		}
	}
	p := MustPath("/dir/inner")
	if remove == nil {
		c.result("Remove populated directory", v.Remove(ctx, p.Parent()), ErrNotEmpty)
		c.contents(v, p, "inside")
		if c.profile.NoOpenRemove {
			before := c.stat(v, p, KindFile, 6)
			writer, closeWriter := c.open(v, p, OpenOptions{Write: true})
			err := v.Remove(ctx, p)
			code, effect := Classify(err)
			c.require(err != nil && code == nil && effect == EffectNone,
				"remove open file: got %v (%v, %v), want sharing failure", err, code, effect)
			c.unchanged(before, c.stat(v, p, KindFile, 6))
			c.contents(v, p, "inside")
			c.write(writer, []byte("I"))
			closeWriter()
			c.contents(v, p, "Inside")
		}
	}
	c.result("Remove", v.Remove(ctx, p), remove)
	if remove != nil {
		c.contents(v, p, "inside")
	} else {
		c.missing(v, p)
		c.result("Remove missing", v.Remove(ctx, p), ErrNotExist)
	}
}

type expectedChild struct {
	name string
	kind Kind
	size int64
}

// Check both observations against the fixture. Agreement alone misses
// a stale kind or size returned by both ReadDir and Lstat.
func (c *conformance) checkChildren(p Path, children ...expectedChild) {
	d, err := c.root.OpenDir(c.ctx, p)
	closeDir := c.acquire("OpenDir "+p.String(), d, err, nil)
	entries, err := d.ReadDir(c.ctx, 0)
	c.result("ReadDir "+p.String(), err, nil)
	closeDir()
	c.require(entries != nil && len(entries) == len(children), "%q should contain %v, got %v", p, children, entries)
	want := make(map[string]expectedChild, len(children))
	for _, child := range children {
		want[child.name] = child
	}
	for _, entry := range entries {
		name := entry.Name.String()
		expected, ok := want[name]
		c.require(ok, "%q: unexpected or repeated child %q", p, name)
		delete(want, name)
		child, err := p.Child(entry.Name)
		c.result("child of "+p.String(), err, nil)
		c.metadata(child.String(), entry.Info, expected.kind, expected.size)
		info := c.stat(c.root, child, expected.kind, expected.size)
		c.unchanged(entry.Info, info)
	}
}

func (c *conformance) renameCases() {
	ctx, v := c.ctx, c.root
	file, dir, empty, missing := MustPath("/file"), MustPath("/dir"), MustPath("/empty"), MustPath("/missing")
	move := func(from, to Path, replace bool, want error) {
		c.result("Rename "+from.String()+" to "+to.String(), v.Rename(ctx, from, to, RenameOptions{Replace: replace}), want)
	}
	if refusal := c.mutationError(c.profile.Rename); refusal != nil {
		move(file, missing, false, refusal)
		c.contents(v, file, "abcde")
		c.missing(v, missing)
		return
	}
	inner := MustPath("/dir/inner")
	for _, replace := range []bool{false, true} {
		move(file, file, replace, nil)
		move(missing, missing, replace, ErrNotExist)
		move(dir, MustPath("/dir/sub"), replace, ErrInvalidPath)
	}
	move(dir, inner, false, ErrExist)
	move(dir, inner, true, ErrInvalidPath)
	// A non-directory cannot replace a directory, even when that
	// directory is nonempty because it contains the source itself.
	move(inner, dir, false, ErrExist)
	move(inner, dir, true, ErrIsDir)
	c.contents(v, inner, "inside")
	move(file, empty, false, ErrExist)
	move(dir, file, false, ErrExist)
	move(file, empty, true, ErrIsDir)
	move(dir, file, true, ErrNotDir)
	move(empty, dir, true, ErrNotEmpty)
	move(file, inner, false, ErrExist)
	c.contents(v, file, "abcde")
	c.contents(v, inner, "inside")
	before := c.stat(v, empty, KindDirectory, 0)
	move(file, inner, true, nil)
	c.missing(v, file)
	if c.profile.NoDirectoryReplace {
		source := c.stat(v, dir, KindDirectory, 0)
		child := c.stat(v, inner, KindFile, 5)
		move(dir, empty, true, ErrNotSupported)
		c.unchanged(source, c.stat(v, dir, KindDirectory, 0))
		c.unchanged(child, c.stat(v, inner, KindFile, 5))
		c.unchanged(before, c.stat(v, empty, KindDirectory, 0))
		c.checkChildren(empty)
		c.checkChildren(dir, expectedChild{"inner", KindFile, 5})
		c.contents(v, inner, "abcde")
		empty = missing // Still require a directory move to a vacant slot.
	}
	move(dir, empty, true, nil)
	c.missing(v, dir)
	c.contents(v, MustPath(empty.String()+"/inner"), "abcde")
}

func (c *conformance) renameRace() {
	from := [...]Path{MustPath("/file"), MustPath("/dir/inner")}
	data := [...]string{"abcde", "inside"}
	to := MustPath("/empty/winner")
	var results [2]error
	startWorkers(2, func(i int) { results[i] = c.root.Rename(c.ctx, from[i], to, RenameOptions{}) })()
	winner := 0
	if results[0] != nil {
		winner = 1
	}
	c.result("rename winner", results[winner], nil)
	c.result("rename collision", results[1-winner], ErrExist)
	c.missing(c.root, from[winner])
	c.contents(c.root, from[1-winner], data[1-winner])
	c.contents(c.root, to, data[winner])
}

// Each link case owns the "new" slot in a separate fixture directory.
func (c *conformance) createLink(p Path, raw string, directory bool, want error, siblings ...expectedChild) {
	v, ctx := c.root, c.ctx
	err := v.CreateSymlink(ctx, p, NewLinkTarget(raw), SymlinkOptions{Directory: directory})
	c.result("CreateSymlink "+p.String(), err, want)
	if want != nil {
		c.missing(v, p)
		c.checkChildren(p.Parent(), siblings...)
		return
	}
	c.linkText(v, p, raw, nil)
	c.result("occupied link", v.CreateSymlink(ctx, p, NewLinkTarget("other"), SymlinkOptions{}), ErrExist)
	c.checkChildren(p.Parent(), append(siblings, expectedChild{"new", KindSymlink, 0})...)
	// Creation can be available even when the factory supplies no links.
	// Exercise both native link kinds and the occupied-slot rules here.
	c.checkSlot(p.String(), KindSymlink, ErrSymlink)
	c.rejectDirectory(ctx, p, ErrSymlink)
	sub, err := v.Sub(ctx, p.Parent())
	c.acquire("Sub for Readlink", sub, err, nil)
	c.linkText(sub, MustPath("/new"), raw, nil)
}

func (c *conformance) links() {
	v, ctx := c.root, c.ctx
	dir, link, dangling := MustPath("/dir"), MustPath("/link"), MustPath("/dangling")
	p := MustPath("/dir/new")
	inner := expectedChild{"inner", KindFile, 6}
	create := c.mutationError(c.profile.CreateSymlink)
	if create == nil {
		refuse := func(label string, policy CreateSecurity) {
			err := v.CreateSymlink(ctx, p, NewLinkTarget("x"), SymlinkOptions{Security: policy})
			c.result(label, err, ErrNotSupported)
			c.missing(v, p)
			c.checkChildren(dir, inner)
		}
		refuse("link foreign owner", CreateSecurity{Owner: foreignOwner()})
		refuse("link foreign group", CreateSecurity{Group: foreignOwner()})
		if c.profile.NoOwnerOnly {
			refuse("link owner only", CreateSecurity{Access: OwnerOnly})
		}
		if c.profile.NoExplicitMode {
			refuse("link mode zero", CreateSecurity{Perm: WithMode(0)})
		}
	}
	if c.profile.Writable && c.profile.SymlinkPermissionDenied {
		create = ErrPermission
	}
	c.createLink(p, "./../missing/", true, create, inner)
	p = MustPath("/empty/new")
	if c.profile.Writable && c.profile.RelativeLinksOnly {
		c.createLink(p, "/dir/inner", false, ErrInvalidLink)
		c.createLink(p, "../dir/inner", false, create)
	} else {
		c.createLink(p, "/dir/inner", false, create)
	}
	c.contents(v, MustPath("/dir/inner"), "inside")
	if !c.profile.Symlinks {
		return
	}
	c.linkText(v, link, "dir", nil)
	c.linkText(v, dangling, "missing", nil)
	c.linkText(v, MustPath("/link/inner"), "", ErrSymlink)
	before := c.stat(v, dir, KindDirectory, 0)
	if c.profile.Writable {
		if c.profile.Mkdir {
			c.result("Mkdir at link", v.Mkdir(ctx, dangling, CreateSecurity{}), ErrExist)
		}
		if c.profile.Chmod {
			original := c.stat(v, link, KindSymlink, 0)
			c.result("Chmod link", v.Chmod(ctx, link, 0500), c.mutationError(c.profile.LinkChmod))
			after := c.stat(v, link, KindSymlink, 0)
			if c.profile.LinkChmod {
				c.require(after.ModeKnown && after.Mode.Perm() == 0500, "link mode after Chmod: %+v", after)
			} else {
				c.unchanged(original, after)
			}
		}
		if c.profile.SetModTime {
			original := c.stat(v, link, KindSymlink, 0)
			stamp := time.Unix(1234567890, 0)
			c.result("SetModTime link", v.SetModTime(ctx, link, stamp), c.mutationError(c.profile.LinkSetModTime))
			after := c.stat(v, link, KindSymlink, 0)
			c.checkModTime(original, after, stamp, c.profile.LinkSetModTime)
		}
		if c.profile.Rename {
			for _, replace := range []bool{false, true} {
				c.result("rename dangling link to itself", v.Rename(ctx, dangling, dangling, RenameOptions{Replace: replace}), nil)
				c.linkText(v, dangling, "missing", nil)
			}
			c.result("link collision", v.Rename(ctx, link, dangling, RenameOptions{}), ErrExist)
			c.linkText(v, dangling, "missing", nil)
			c.result("replace link", v.Rename(ctx, link, dangling, RenameOptions{Replace: true}), nil)
			c.missing(v, link)
			link = dangling
		}
		c.linkText(v, link, "dir", nil)
		if c.profile.Remove {
			c.result("Remove link", v.Remove(ctx, link), nil)
			c.missing(v, link)
		}
	}
	c.unchanged(before, c.stat(v, dir, KindDirectory, 0))
	c.contents(v, MustPath("/dir/inner"), "inside")
}

func (c *conformance) checkModTime(before, after Info, stamp time.Time, applied bool) {
	if applied {
		c.require(after.ModTimeKnown && after.ModTime.Equal(stamp), "SetModTime: %+v", after)
		// Only the timestamp may change. Compare the other fields when
		// both observations are available, just as for a refused update.
		before.ModTimeKnown = false
	}
	c.unchanged(before, after)
}

func (c *conformance) metadataChanges() {
	ctx, v, p := c.ctx, c.root, MustPath("/file")
	missing := MustPath("/missing")
	before := c.stat(v, p, KindFile, 5)
	stamp := time.Unix(1234567890, 0)
	if c.profile.Writable && c.profile.Chmod {
		c.result("Chmod missing", v.Chmod(ctx, missing, 0600), ErrNotExist)
	}
	if c.profile.Writable && c.profile.SetModTime {
		c.result("SetModTime missing", v.SetModTime(ctx, missing, stamp), ErrNotExist)
	}
	refused := c.mutationError(false)
	c.result("Chmod type bit", v.Chmod(ctx, p, fs.ModeDir), refused)
	c.unchanged(before, c.stat(v, p, KindFile, 5))
	c.result("Chown unmapped", v.Chown(ctx, p, foreignOwner(), OptionalPrincipal{}), refused)
	c.unchanged(before, c.stat(v, p, KindFile, 5))
	if c.profile.Writable && c.profile.Chown {
		c.require(before.Owner.Set && before.Group.Set, "missing principals for Chown")
		c.result("Chown missing", v.Chown(ctx, missing, before.Owner, before.Group), ErrNotExist)
		for _, pair := range [][2]OptionalPrincipal{{before.Owner, {}}, {{}, before.Group}, {before.Owner, before.Group}} {
			c.result("Chown", v.Chown(ctx, p, pair[0], pair[1]), nil)
			c.unchanged(before, c.stat(v, p, KindFile, 5))
		}
	}
	c.missing(v, missing)
	modeErr, timeErr := c.mutationError(c.profile.Chmod), c.mutationError(c.profile.SetModTime)
	c.result("Chmod", v.Chmod(ctx, p, 0400), modeErr)
	after := c.stat(v, p, KindFile, 5)
	if modeErr == nil {
		c.require(after.ModeKnown && after.Mode.Perm() == 0400, "Chmod: %+v", after)
	} else {
		c.unchanged(before, after)
	}
	c.result("SetModTime", v.SetModTime(ctx, p, stamp), timeErr)
	timed := c.stat(v, p, KindFile, 5)
	c.checkModTime(after, timed, stamp, timeErr == nil)
	c.contents(v, p, "abcde")
}

// Each supported method must stop at the same failing parent. Refusing
// either rename operand must preserve the original source.
func (c *conformance) traversalChanges() {
	ctx, v := c.ctx, c.root
	file := MustPath("/file")
	for _, tc := range []struct {
		parent string
		want   error
	}{
		{"/missing", ErrNotExist}, {"/file", ErrNotDir}, {"/link", ErrSymlink},
	} {
		if tc.parent == "/link" && !c.profile.Symlinks {
			continue
		}
		p := MustPath(tc.parent + "/new")
		c.linkText(v, p, "", tc.want)
		if !c.profile.Writable {
			continue
		}
		if c.profile.Mkdir {
			c.result("Mkdir parent", v.Mkdir(ctx, p, CreateSecurity{}), tc.want)
		}
		if c.profile.Remove {
			c.result("Remove parent", v.Remove(ctx, p), tc.want)
		}
		if c.profile.Rename {
			c.result("Rename source parent", v.Rename(ctx, p, file, RenameOptions{Replace: true}), tc.want)
			c.result("Rename destination parent", v.Rename(ctx, file, p, RenameOptions{}), tc.want)
		}
		if c.profile.CreateSymlink {
			c.result("CreateSymlink parent", v.CreateSymlink(ctx, p, NewLinkTarget("x"), SymlinkOptions{}), tc.want)
		}
		if c.profile.Chmod {
			c.result("Chmod parent", v.Chmod(ctx, p, 0700), tc.want)
		}
		if c.profile.Chown {
			c.result("Chown parent", v.Chown(ctx, p, foreignOwner(), OptionalPrincipal{}), tc.want)
		}
		if c.profile.SetModTime {
			c.result("SetModTime parent", v.SetModTime(ctx, p, time.Time{}), tc.want)
		}
	}
	c.contents(v, file, "abcde")
	c.missing(v, MustPath("/dir/new"))
}
