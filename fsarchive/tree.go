package fsarchive

import (
	"archive/tar"
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/asciimoth/gofs"
	"github.com/asciimoth/gofs/internal/backend"
)

// An explicit header replaces only the member data of a synthetic
// directory. Hard links also copy just this part of the regular node.
type memberData struct {
	info   gofs.Info
	target string
	file   *payload
}

type node struct {
	memberData
	children map[string]*node
	explicit bool
	order    atomic.Pointer[[]childRef] // Filled lazily after publication.
}

type childRef struct {
	name gofs.Name
	node *node
}

func directory() *node {
	n := new(node)
	n.info.Kind = gofs.KindDirectory
	return n
}

type builder struct {
	ctx     context.Context
	format  Format
	limits  Limits // Aggregate fields count down.
	root    *node
	pool    *pool
	objects int64
	links   map[*node]string // Unresolved hard links and their original member names.
}

func (b *builder) check() error {
	if err := b.ctx.Err(); err != nil {
		return backend.ContextError(b.ctx, "fsarchive.Open", gofs.Path{}, err)
	}
	return nil
}

func charge(remaining *int64, n uint64, budget string) error {
	left, ok := spend(*remaining, n)
	if !ok {
		return limit(budget)
	}
	*remaining = left
	return nil
}

func (b *builder) payload(size uint64, kind gofs.Kind) error {
	if size > uint64(b.limits.MaxMemberBytes) {
		return limit("member bytes")
	}
	if kind == gofs.KindSymlink && size > uint64(b.limits.MaxLinkBytes) {
		return limit("link bytes")
	}
	return charge(&b.limits.MaxTotalBytes, size, "total bytes")
}

// canonical removes only format markers. Cleaning could turn a rejected
// traversal or an empty component into a different, admissible member.
func (b *builder) canonical(name string, dir bool) (string, error) {
	if name == "" || name[0] == '/' {
		return "", malformed("name", gofs.ErrInvalidPath)
	}
	if b.format == ZIP {
		letter := name[0] | 0x20
		if strings.Contains(name, `\`) || len(name) >= 2 && name[1] == ':' && 'a' <= letter && letter <= 'z' {
			return "", malformed("ZIP name", gofs.ErrInvalidName)
		}
	} else {
		if dir && (name == "." || name == "./") {
			return "", nil
		}
		name = strings.TrimPrefix(name, "./")
	}
	if dir {
		name = strings.TrimSuffix(name, "/")
	}
	rest := name
	for depth := int64(1); ; depth++ {
		part, next, more := strings.Cut(rest, "/")
		if _, err := gofs.ParseName(part); err != nil {
			return "", malformed("name", err)
		}
		if depth > b.limits.MaxDepth {
			return "", limit("depth")
		}
		if !more {
			return name, nil
		}
		rest = next
	}
}

func (b *builder) insert(member string, n memberData) (*node, error) {
	name, err := b.canonical(member, n.info.IsDir())
	if err != nil {
		return nil, err
	}
	current := b.root
	for rest := name; rest != ""; {
		part, next, _ := strings.Cut(rest, "/")
		if !current.info.IsDir() {
			return nil, malformed("non-directory prefix", gofs.ErrNotDir)
		}
		if current.children[part] == nil {
			if err := charge(&b.limits.MaxNodes, 1, "nodes"); err != nil {
				return nil, err
			}
			if current.children == nil {
				current.children = make(map[string]*node)
			}
			current.children[part] = directory()
		}
		current, rest = current.children[part], next
	}
	if current.explicit || !n.info.IsDir() && len(current.children) != 0 {
		return nil, malformed("name collision", gofs.ErrExist)
	}
	if n.file != nil {
		// Never expose the referent's path through an alias in a subview.
		b.objects++
		n.file.object = strconv.FormatInt(b.objects, 10)
	}
	current.explicit = true
	current.memberData = n
	if n.info.IsRegular() && n.file == nil {
		if b.links == nil {
			b.links = make(map[*node]string)
		}
		b.links[current] = member
	}
	return current, nil
}

// Resolve hard links iteratively from the image root. Removing visited
// aliases detects cycles. A resolved chain becomes a single shared payload.
func (b *builder) bindLinks() error {
	var chain []*node
	for start := range b.links {
		chain = chain[:0]
		n := start
		for n.file == nil {
			// Report the alias whose own target failed, regardless of
			// which link in the chain the map iteration selected first.
			name := b.links[n]
			if err := b.check(); err != nil {
				return memberError(name, err)
			}
			next, err := b.hardLinkTarget(n.target)
			if err != nil {
				return memberError(name, err)
			}
			delete(b.links, n)
			if _, pending := b.links[next]; !pending && next.file == nil {
				return memberError(name, malformed("hard link cycle", tar.ErrHeader))
			}
			chain = append(chain, n)
			n = next
		}
		for _, alias := range chain {
			alias.memberData = n.memberData
		}
	}
	return nil
}

func (b *builder) hardLinkTarget(target string) (*node, error) {
	name, err := b.canonical(target, false)
	if err != nil {
		return nil, err
	}
	n := b.root
	for rest := name; rest != ""; {
		part, next, _ := strings.Cut(rest, "/")
		n = n.children[part]
		if n == nil {
			return nil, malformed("missing hard link target", fmt.Errorf("%q: %w", target, tar.ErrHeader))
		}
		rest = next
	}
	if !n.info.IsRegular() {
		return nil, malformed("hard link kind", fmt.Errorf("%q: %w", target, tar.ErrHeader))
	}
	return n, nil
}
