package api

import (
	"context"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	previewLifetime   = 10 * time.Minute
	previewMaxRenders = 128
	previewMaxBytes   = 32 << 20
)

// A worker renders the same master PNG for every requested width and encoding.
type previewKey struct {
	client                    uuid.UUID
	file, version, view, mode string
}
type previewVariant struct {
	width  int
	format string
}

type previewCache struct {
	mu    sync.Mutex
	items map[previewKey]*cachedRender
}

type cachedRender struct {
	// The cache mutex protects lease counts and last use. Leased entries
	// cannot expire or be evicted while their callers are doing I/O.
	users         int
	used, expires time.Time

	// Only one caller at a time may submit or transform this render. Polling
	// drops the guard, so another caller can select its own wait duration.
	guard    chan struct{}
	id       uuid.UUID
	variants map[previewVariant][]byte
}

func (e *cachedRender) lock(ctx context.Context) bool {
	select {
	case e.guard <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}
func (e *cachedRender) unlock() { <-e.guard }

func (c *previewCache) acquire(key previewKey, now time.Time) *cachedRender {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[previewKey]*cachedRender)
	}
	e := c.items[key]
	if e == nil || e.users == 0 && !now.Before(e.expires) {
		e = &cachedRender{expires: now.Add(previewLifetime), guard: make(chan struct{}, 1)}
		c.items[key] = e
	}
	e.used = now
	e.users++
	return e
}

// Bound retained bytes independently of the number of worker jobs. At most
// four active requests can hold additional buffers, bounded by the HTTP gate.
func (c *previewCache) release(key previewKey, e *cachedRender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.users--
	if e.users != 0 {
		return
	}
	if e.id == uuid.Nil {
		delete(c.items, key)
	}
	for {
		size := 0
		var oldest previewKey
		var first time.Time
		for k, v := range c.items {
			if v.users != 0 {
				continue
			}
			if first.IsZero() || v.used.Before(first) {
				first, oldest = v.used, k
			}
			for _, data := range v.variants {
				size += cap(data)
			}
		}
		if first.IsZero() || len(c.items) <= previewMaxRenders && size <= previewMaxBytes {
			return
		}
		delete(c.items, oldest)
	}
}
