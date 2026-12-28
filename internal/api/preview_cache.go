package api

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/settings"
)

type previewKey struct {
	client                    uuid.UUID
	file, version, view, mode string
}
type previewVariant struct {
	width  int
	format string
}

type previewStats struct {
	Entries  int    `json:"entries"`
	Pending  int    `json:"pending"`
	Variants int    `json:"variants"`
	Bytes    int64  `json:"bytes"`
	Hits     uint64 `json:"hits"`
	Misses   uint64 `json:"misses"`
}

type previewCache struct {
	mu           sync.Mutex
	policy       settings.PreviewPolicy
	items        map[previewKey]*cachedRender
	hits, misses uint64
}

type cachedRender struct {
	// Protected by previewCache.mu. A lease pins the entry during normal
	// eviction. Explicit invalidation may detach it without stopping any I/O.
	users         int
	used, created time.Time
	completed     bool
	variants      map[previewVariant][]byte

	// Only admission, status reconciliation and encoding hold this guard.
	// Never take it while holding the cache mutex or while polling.
	guard chan struct{}
	id    uuid.UUID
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

// A slow database read cannot roll back a policy or undo a clear on this
// replica. Keep pending job IDs so that repeating a 202 never needs another
// submission just because the operator freed the image cache.
func (c *previewCache) configureLocked(p settings.PreviewPolicy, now time.Time) {
	if c.items == nil {
		c.items = make(map[previewKey]*cachedRender)
	}
	if p.Revision > c.policy.Revision || c.policy.CacheEntries == 0 {
		if p.CacheEpoch != c.policy.CacheEpoch {
			for key, e := range c.items {
				if e.completed {
					e.variants = nil
					delete(c.items, key)
				}
			}
			c.hits, c.misses = 0, 0
		}
		c.policy = p
	}
	c.trimLocked(now)
}

func (c *previewCache) acquire(key previewKey, now time.Time, p settings.PreviewPolicy) *cachedRender {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configureLocked(p, now)
	if !c.policy.Enabled {
		return nil
	}
	e := c.items[key]
	if e == nil {
		e = &cachedRender{created: now, guard: make(chan struct{}, 1)}
		c.items[key] = e
	}
	e.used = now
	e.users++
	return e
}

func (c *previewCache) release(key previewKey, e *cachedRender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.users--
	if e.users != 0 || c.items[key] != e {
		return
	}
	if e.id == uuid.Nil {
		delete(c.items, key)
	}
	c.trimLocked(time.Now())
}

func (c *previewCache) lookup(e *cachedRender, v previewVariant, count bool) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	data := e.variants[v]
	if count {
		if data != nil {
			c.hits++
		} else {
			c.misses++
		}
	}
	return data
}

func (c *previewCache) forget(e *cachedRender) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e.variants = nil
	e.completed = false
}

func (c *previewCache) remember(key previewKey, e *cachedRender, v previewVariant, data []byte, epoch int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items[key] != e || epoch != c.policy.CacheEpoch {
		return
	}
	e.completed = true
	if c.policy.CacheMiB == 0 || int64(cap(data)) > int64(c.policy.CacheMiB)<<20 {
		return
	}
	if e.variants == nil {
		e.variants = make(map[previewVariant][]byte)
	}
	if len(e.variants) >= 8 {
		for k := range e.variants {
			delete(e.variants, k)
			break
		}
	}
	e.variants[v] = data
}

func (c *previewCache) snapshot(p settings.PreviewPolicy, now time.Time) (settings.PreviewPolicy, previewStats) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.configureLocked(p, now)
	out := previewStats{Hits: c.hits, Misses: c.misses}
	for _, e := range c.items {
		if e.completed {
			out.Entries++
		} else {
			out.Pending++
		}
		out.Variants += len(e.variants)
		out.Bytes += e.size()
	}
	return c.policy, out
}

func (e *cachedRender) size() int64 {
	var size int64
	for _, b := range e.variants {
		size += int64(cap(b))
	}
	return size
}

// Pending IDs have a separate bounded lifetime so shrinking the image
// cache cannot cause duplicate submissions while clients poll a 202.
const maxPendingPreviews = 128

// Entries in use can temporarily exceed a new limit. The final release
// applies the same limits again without racing the active requests.
func (c *previewCache) trimLocked(now time.Time) {
	ttl := time.Duration(c.policy.CacheMinutes) * time.Minute
	limit := int64(c.policy.CacheMiB) << 20
	var total int64
	var ready, pending int
	for k, e := range c.items {
		expires := e.created.Add(ttl)
		if !e.completed {
			expires = e.used.Add(10 * time.Minute)
		}
		if e.users == 0 && !now.Before(expires) {
			delete(c.items, k)
			continue
		}
		if !e.completed {
			pending++
			continue
		}
		ready++
		if limit == 0 {
			e.variants = nil
		}
		total += e.size()
	}
	if ready <= c.policy.CacheEntries && pending <= maxPendingPreviews && total <= limit {
		return
	}
	keys := make([]previewKey, 0, len(c.items))
	for k, e := range c.items {
		if e.users == 0 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(a, b previewKey) int { return c.items[a].used.Compare(c.items[b].used) })
	for _, k := range keys {
		e := c.items[k]
		switch {
		case !e.completed:
			if pending > maxPendingPreviews {
				delete(c.items, k)
				pending--
			}
		case ready > c.policy.CacheEntries:
			total -= e.size()
			delete(c.items, k)
			ready--
		case total > limit:
			// Reuse the job even when its encoded thumbnails must be evicted.
			total -= e.size()
			e.variants = nil
		}
	}
}
