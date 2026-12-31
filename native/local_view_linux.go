package native

import (
	"context"
	"os"

	"github.com/asciimoth/gofs"
)

// @ requires canonicalPath(p.value) && len(p.value) <= maxPathLen
// @ ensures err == nil ==> view != nil && view.viewState()
// @ ensures err != nil ==> view == nil
func openLocalPath(p gofs.Path) (view gofs.FS, err error) {
	fd, err := bindLocal(p, linuxOpenat2)
	if err != nil {
		return nil, err
	}
	// @ establishLocalSentinels()
	return newLocalView(fd), nil
}

// @ requires base != nil && os.Initialized(base)
// @ ensures err == nil ==> fd != nil && os.Initialized(fd)
func bindLocalFile(base *os.File) (fd *os.File, err error) {
	return bindLocalBase(base, "OpenLocalFromFile", gofs.Root(), linuxOpenat2)
}

// @ requires ctx != nil && root != nil && os.Initialized(root) && localSentinels() && len(p.value) > 0
// @ requires validFlags(o) && validSecurity(o.Security)
// @ ensures err == nil ==> result != nil
func acquireLocalStream(ctx context.Context, root *os.File, p gofs.Path, o gofs.OpenOptions) (result *os.File, err error) {
	return openLocalStream(ctx, root, p, o, linuxOpenat2, linuxReopen)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> result != nil && ctx != nil && len(p.value) > 0 && localSentinels()
// @ ensures err == nil && !read ==> os.Initialized(result)
func (v *localFS) selectDirectory(ctx context.Context, op string, p gofs.Path, read bool /*@ , ghost q perm @*/) (result *os.File, err error) {
	if !read {
		return v.selectPathFD(ctx, op, p, linuxSubFlags /*@ , q @*/)
	}
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, err
	}
	return openLocalDirectory(root, p, linuxOpenat2)
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> ctx != nil && len(p.value) > 0
// @ ensures err != nil ==> result == Info{}
// @ ensures err == nil ==> KindFile <= result.Kind && result.Kind <= KindOther
// @ ensures result.SizeKnown ==> result.Kind == KindFile && result.Size >= 0
func (v *localFS) Lstat(ctx context.Context, p gofs.Path /*@ , ghost q perm @*/) (result gofs.Info, err error) {
	f, err := v.selectPathFD(ctx, "Lstat", p, linuxLstatFlags) // @ with: q
	if err != nil {
		return gofs.Info{}, err
	}
	info, err := statLocalAt(f, "")
	if err = joinLocalClose(err, f); err != nil {
		return gofs.Info{}, localFailure("Lstat", p, "stat", err, gofs.EffectNone)
	}
	return info, nil
}

// @ requires 0 < q && q <= 1 && acc(v.viewState(), q)
// @ ensures acc(v.viewState(), q)
// @ ensures err == nil ==> result != nil && os.Initialized(result) && localSentinels() && ctx != nil && len(p.value) > 0
func (v *localFS) selectPathFD(ctx context.Context, op string, p gofs.Path, flags uint64 /*@ , ghost q perm @*/) (result *os.File, err error) {
	// @ share result, err
	root, err := v.ref(ctx, op, p) // @ with: q
	if err != nil {
		return nil, err
	}
	if p.IsRoot() {
		return root, nil
	}
	defer finishLocal(root, &result, &err, op, p, gofs.EffectNone)
	result, err = openLocalFD(linuxOpenat2, root, linuxRelative(p), flags, 0)
	if err != nil {
		return nil, linuxLookupFailure(op, p, "lookup", err)
	}
	return result, nil
}
