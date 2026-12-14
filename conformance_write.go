package gofs

import (
	"bytes"
	"fmt"
	"sync"
)

func (c *conformance) byteNames() {
	want := make(map[Name]int64)
	for i, raw := range []string{"\xff", "%FF", "a%2Fb", "a\\b", "a\nb"} {
		p := MustPath("/empty/" + raw)
		f, closeFile := c.open(c.root, p, OpenOptions{Create: true, Exclusive: c.profile.Exclusive, Write: true})
		c.write(f, make([]byte, i+1))
		closeFile()
		want[MustName(raw)] = int64(i + 1)
	}
	d, err := c.root.OpenDir(c.ctx, MustPath("/empty"))
	closeDir := c.acquire("OpenDir /empty", d, err, nil)
	c.closeRoot()
	entries := c.drain(d, 1, len(want))
	closeDir()
	for _, e := range entries {
		size, ok := want[e.Name]
		c.require(ok, "unexpected or repeated byte name %q", e.Name)
		c.metadata(e.Name.String(), e.Info, KindFile, size)
		delete(want, e.Name)
	}
	c.require(len(want) == 0, "missing byte names: %v", want)
}

// Start workers together. The caller must join them before checking
// results or releasing their handles.
func startWorkers(count int, work func(int)) (wait func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(count)
	for i := range count {
		go func() {
			defer wg.Done()
			<-start
			work(i)
		}()
	}
	close(start)
	return wg.Wait
}

func (c *conformance) exclusiveRace() {
	child, err := c.root.Sub(c.ctx, MustPath("/dir"))
	c.acquire("Sub /dir", child, err, nil)
	views := [...]FS{c.root, child}
	paths := [...]Path{MustPath("/dir/new"), MustPath("/new")}
	opts := OpenOptions{Write: true, Create: true, Exclusive: true}
	var results [24]struct {
		f        File
		err      error
		acquired bool
	}
	wait := startWorkers(len(results), func(i int) {
		results[i].f, results[i].err = views[i%2].Open(c.ctx, paths[i%2], opts)
	})
	wait()
	// Register all releases before reporting a fault in any one worker.
	for i, r := range results {
		results[i].acquired = c.own("exclusive create", r.f) != nil
	}
	winners := 0
	for i, r := range results {
		if r.err == nil {
			c.require(r.acquired, "exclusive create %d succeeded without a file", i)
			winners++
		} else {
			c.require(r.f == nil, "exclusive create %d returned %T with %v", i, r.f, r.err)
			c.result("exclusive create", r.err, ErrExist)
		}
	}
	c.require(winners == 1, "exclusive create had %d winners, want one", winners)
	// The name is reserved before the winner writes or closes.
	for i, v := range views {
		c.stat(v, paths[i], KindFile, 0)
	}
}

func (c *conformance) concurrentAppend() {
	const writers, blocks, size = 16, 8, 32
	const total = writers * blocks * size
	p := MustPath("/new")
	var handles [writers]File
	var releases [writers]func()
	for i := range handles {
		handles[i], releases[i] = c.open(c.root, p, OpenOptions{
			Write: true, Create: true, Append: true, Coherent: c.profile.Coherent,
		})
	}

	var failures [writers]error
	wait := startWorkers(writers, func(i int) {
		for j := range blocks {
			tag := byte(i*blocks + j)
			block := bytes.Repeat([]byte{tag}, size)
			if n, err := handles[i].Write(block); n != size || err != nil {
				failures[i] = fmt.Errorf("block %d: append = %d, %v", j, n, err)
				return
			}
			if bytes.Count(block, []byte{tag}) != size {
				failures[i] = fmt.Errorf("block %d: append changed input to %x", j, block)
				return
			}
		}
	})
	if c.profile.KnownSize && c.profile.Coherent {
		defer wait() // Also join on a fatal metadata assertion.
		c.observeAppends(p, size, total)
	}
	wait()
	for i, err := range failures {
		c.require(err == nil, "writer %d: %v", i, err)
	}
	for _, release := range releases {
		release()
	}
	f, _ := c.open(c.root, p, OpenOptions{Coherent: c.profile.Coherent})
	content := c.readAll(f, total)
	c.require(len(content) == total, "read after append: %d bytes, want %d", len(content), total)
	// Each writer's sequence must occur once, in order, with intact blocks.
	var seen [writers]int
	for len(content) > 0 {
		tag := content[0]
		i, j := int(tag)/blocks, int(tag)%blocks
		c.require(i < writers && j == seen[i] && bytes.Equal(content[:size], bytes.Repeat([]byte{tag}, size)),
			"invalid append block %x after %v", content[:size], seen)
		seen[i]++
		content = content[size:]
	}
}

// Without truncation, each fresh observation must be at least as large
// as the previous one, including the first stat after a listing.
func (c *conformance) observeAppends(p Path, size, total int64) {
	name, _ := p.Base()
	var previous int64
	for range total / size {
		info, err := c.root.Lstat(c.ctx, p)
		c.result("stat during append", err, nil)
		c.require(info.SizeKnown && info.Size >= previous && info.Size <= total && info.Size%size == 0,
			"stat during append after size %d: %+v", previous, info)
		d, err := c.root.OpenDir(c.ctx, Root())
		closeDir := c.acquire("open directory during append", d, err, nil)
		entries, err := d.ReadDir(c.ctx, 0)
		closeDir()
		c.result("listing during append", err, nil)
		var current Info
		for _, entry := range entries {
			if entry.Name == name {
				current = entry.Info
			}
		}
		c.require(current.SizeKnown && current.Size >= info.Size && current.Size <= total && current.Size%size == 0,
			"listing during append after size %d: %+v", info.Size, current)
		previous = current.Size
	}
}
