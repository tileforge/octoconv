package api

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tileforge/octoconv/internal/accounts"
	"github.com/tileforge/octoconv/internal/jobs"
	"github.com/tileforge/octoconv/internal/library"
	"github.com/tileforge/octoconv/internal/settings"
	"github.com/tileforge/octoconv/internal/workerproto"
	"golang.org/x/image/webp"
)

func previewFixture(t *testing.T) (*Server, *fakeRepo, library.Library, library.Entry) {
	t.Helper()
	id := uuid.New()
	repo := &fakeRepo{createdID: id}
	store := libraryFake()
	var poster bytes.Buffer
	if err := png.Encode(&poster, image.NewNRGBA(image.Rect(0, 0, 512, 256))); err != nil {
		t.Fatal(err)
	}
	store.dataByKey["result"] = poster.Bytes()
	repo.outputs = []jobs.Output{{Role: jobs.OutputRolePrimary, ObjectKey: "result", Format: "png", SizeBytes: int64(poster.Len())}}
	srv, client := newTestServer(repo, store, &fakeQueue{})
	srv.SetCapabilityCatalog(testPreviews{&fakeCatalog{match: workerproto.Match{CapabilityID: "octoconv.render.image", CapabilityVersion: 1, ClientOperation: "render", LegacyOperation: "render", LegacyEngine: "image", ParameterSchema: []byte("{}")}, found: true}})
	repo.getJob = &jobs.Job{ID: id, ClientID: client.client.ID, Status: jobs.StatusDone}
	lib := library.Library{Store: store, Client: client.client.ID}
	data := pngBytesFixture()
	e, err := lib.Add(t.Context(), library.Entry{Name: "part.png", Format: "png", Kind: library.Upload, Size: int64(len(data))}, func(k string) error { store.dataByKey[k] = data; return nil })
	if err != nil {
		t.Fatal(err)
	}
	return srv, repo, lib, e
}

func previewRequest(h http.Handler, id, query string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := authed(httptest.NewRequest(http.MethodGet, "/v1/files/"+id+"/preview"+query, nil))
	h.ServeHTTP(rec, req)
	return rec
}

func TestDynamicPreviewVariants(t *testing.T) {
	srv, repo, lib, e := previewFixture(t)
	h := srv.Routes()
	rec := previewRequest(h, e.ID, "?width=300&format=webp")
	cfg, err := webp.DecodeConfig(bytes.NewReader(rec.Body.Bytes()))
	if rec.Code != 200 || !rec.Flushed || rec.Header().Get("Content-Type") != "image/webp" || err != nil || cfg.Width != 300 || cfg.Height != 150 {
		t.Fatalf("%d %v %v", rec.Code, cfg, err)
	}
	calls := repo.preAdmitCalls
	if calls == 0 || repo.created == nil || repo.created.Operation != "render" {
		t.Fatal("no render")
	}
	next := previewRequest(h, e.ID, "?format=png&width=1200")
	cfg, err = png.DecodeConfig(bytes.NewReader(next.Body.Bytes()))
	if next.Code != 200 || err != nil || cfg.Width != 1200 || cfg.Height != 600 || repo.preAdmitCalls != calls {
		t.Fatalf("PNG %d %v %v", next.Code, cfg, err)
	}
	delete(lib.Store.(*libraryStoreFake).dataByKey, "result")
	hit := previewRequest(h, e.ID, "?format=webp&wait=0&width=300")
	if hit.Code != 200 || !bytes.Equal(hit.Body.Bytes(), rec.Body.Bytes()) || hit.Header().Get("Cache-Control") != "private, no-store" || repo.preAdmitCalls != calls {
		t.Fatalf("cache hit %d", hit.Code)
	}
	if err := lib.Delete(t.Context(), e.ID, e.Version); err != nil {
		t.Fatal(err)
	}
	if rec := previewRequest(h, e.ID, "?format=webp&width=300"); rec.Code != 404 {
		t.Fatalf("deleted file %d", rec.Code)
	}
}

func TestDynamicPreviewConcurrent(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	h := srv.Routes()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			rec := previewRequest(h, e.ID, "?format=png&width=300")
			if rec.Code != 200 {
				t.Errorf("result %d %s", rec.Code, rec.Body)
			}
		})
	}
	wg.Wait()
	if repo.preAdmitCalls != 2 {
		t.Fatalf("expected one stored upload with its two quota checks, got %d", repo.preAdmitCalls)
	}
}

func TestDynamicPreviewPolling(t *testing.T) {
	srv, repo, lib, e := previewFixture(t)
	h := srv.Routes()
	repo.getJob.Status = jobs.StatusQueued
	rec := previewRequest(h, e.ID, "?wait=0")
	if rec.Code != 202 || !strings.Contains(rec.Body.String(), repo.createdID.String()) {
		t.Fatalf("pending %d %s", rec.Code, rec.Body)
	}
	calls := repo.preAdmitCalls
	repo.getJob.Status = jobs.StatusDone
	if next := previewRequest(h, e.ID, "?wait=0"); next.Code != 200 || repo.preAdmitCalls != calls {
		t.Fatalf("poll %d", next.Code)
	}
	if _, err := lib.Update(t.Context(), e.ID, e.Version, "new.png", "", false); err != nil {
		t.Fatal(err)
	}
	repo.getJob.Status = jobs.StatusFailed
	if next := previewRequest(h, e.ID, ""); next.Code != 409 || repo.preAdmitCalls <= calls {
		t.Fatalf("version %d", next.Code)
	}
	calls = repo.preAdmitCalls
	repo.getJob.Status = jobs.StatusDone
	if next := previewRequest(h, e.ID, ""); next.Code != 200 || repo.preAdmitCalls <= calls {
		t.Fatalf("retry %d", next.Code)
	}
}

func TestDynamicPreviewParameters(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	h := srv.Routes()
	for _, q := range []string{"width=0", "width=1281", "format=jpg", "width=44&width=300", "url=https://example.org", "wait=31", "mode=", "view=front", "mode=realistic", "width=300;wait=1"} {
		if rec := previewRequest(h, e.ID, "?"+q); rec.Code != 400 && rec.Code != 422 {
			t.Errorf("%q got %d", q, rec.Code)
		}
	}
	if repo.created != nil {
		t.Fatal("admitted invalid request")
	}
	opts, ok := parsePreview("view=front&mode=realistic&width=300&format=webp", "step")
	if !ok || opts.view != "front" || opts.mode != "realistic" || opts.width != 300 {
		t.Fatalf("CAD options %+v", opts)
	}
	for _, q := range []string{"view=invalid", "mode=rough", "view=front&view=left"} {
		if _, ok := parsePreview(q, "step"); ok {
			t.Fatalf("accepted %s", q)
		}
	}
}

func TestPreviewCacheIsolationAndExpiry(t *testing.T) {
	var cache previewCache
	policy := settings.DefaultPreviews()
	key := previewKey{client: uuid.New(), file: "file", version: "one"}
	start := time.Now()
	entry := cache.acquire(key, start, policy)
	entry.id = uuid.New()
	cache.release(key, entry)
	other := key
	other.client = uuid.New()
	different := cache.acquire(other, start, policy)
	if different.id != uuid.Nil {
		t.Fatal("reused another client's render")
	}
	cache.release(other, different)
	expired := cache.acquire(key, start.Add(time.Hour), policy)
	if expired.id != uuid.Nil {
		t.Fatal("reused expired entry")
	}
	cache.release(key, expired)
}

func TestPreviewDecodeBounds(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 1, 2049))); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{buf.Bytes(), []byte("not a png")} {
		if _, err := encodePreview(context.Background(), data, previewVariant{width: 300, format: "webp"}); err == nil {
			t.Fatal("bad poster accepted")
		}
	}
}

func TestDynamicPreviewViewer(t *testing.T) {
	srv, _, _, e := previewFixture(t)
	h := srv.Routes()
	if rec := previewRequest(h, e.ID, ""); rec.Code != 200 {
		t.Fatalf("initial render %d", rec.Code)
	}
	req := authed(httptest.NewRequest("GET", "/v1/files/"+e.ID+"/preview", nil))
	req = req.WithContext(context.WithValue(req.Context(), workspaceKey{}, accounts.Session{User: accounts.User{Role: accounts.Viewer}}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Fatalf("viewer got %d on cached file", rec.Code)
	}
}

func TestPreviewCacheEviction(t *testing.T) {
	var cache previewCache
	policy := settings.DefaultPreviews()
	first := previewKey{file: "first"}
	now := time.Now()
	for i := range policy.CacheEntries + 1 {
		key := first
		if i > 0 {
			key.file = uuid.NewString()
		}
		e := cache.acquire(key, now.Add(time.Duration(i)*time.Second), policy)
		e.id = uuid.New()
		e.completed = true
		cache.release(key, e)
	}
	if len(cache.items) != policy.CacheEntries || cache.items[first] != nil {
		t.Fatal("render count not bounded in order of use")
	}
	entry := cache.acquire(first, now.Add(3*time.Minute), policy)
	entry.id = uuid.New()
	entry.completed = true
	entry.variants = map[previewVariant][]byte{{width: 640, format: "png"}: make([]byte, 1, (policy.CacheMiB<<20)+1)}
	cache.release(first, entry)
	if len(entry.variants) != 0 || cache.items[first] != entry {
		t.Fatal("byte eviction should keep only the render reference")
	}
}

func TestDynamicPreviewTransientError(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	h := srv.Routes()
	repo.getErr = context.DeadlineExceeded
	rec := previewRequest(h, e.ID, "")
	if rec.Code != 503 || rec.Header().Get("Location") == "" {
		t.Fatalf("result %d", rec.Code)
	}
	calls := repo.preAdmitCalls
	repo.getErr = nil
	if rec := previewRequest(h, e.ID, ""); rec.Code != 200 || calls != repo.preAdmitCalls {
		t.Fatalf("duplicate after transient error %d", rec.Code)
	}
}

func TestDynamicPreviewRejectsOversizePoster(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	repo.outputs[0].SizeBytes = 25 << 20
	if rec := previewRequest(srv.Routes(), e.ID, ""); rec.Code != 503 {
		t.Fatalf("result %d", rec.Code)
	}
}

func TestPreviewCacheRevisionAndClearDuringUse(t *testing.T) {
	var cache previewCache
	policy := settings.DefaultPreviews()
	policy.Revision = 1
	key := previewKey{file: "one"}
	v := previewVariant{width: 128, format: "png"}
	now := time.Now()
	active := cache.acquire(key, now, policy)
	active.id = uuid.New()
	cache.remember(key, active, v, []byte{1}, 0)
	cache.lookup(active, v, true)
	cleared := policy
	cleared.Revision++
	cleared.CacheEpoch++
	_, stats := cache.snapshot(cleared, now)
	if stats != (previewStats{}) {
		t.Fatalf("clear left %+v", stats)
	}
	fresh := cache.acquire(key, now, cleared)
	fresh.id = uuid.New()
	cache.remember(key, fresh, v, []byte{2}, 1)
	cache.release(key, fresh)
	cache.remember(key, active, v, []byte{3}, 0)
	cache.release(key, active)
	current, stats := cache.snapshot(policy, now)
	if current != cleared || stats.Entries != 1 || stats.Variants != 1 || !bytes.Equal(cache.lookup(fresh, v, false), []byte{2}) {
		t.Fatalf("stale update changed cache %+v %+v", current, stats)
	}
	short := cleared
	short.CacheMinutes = 1
	short.Revision++
	_, stats = cache.snapshot(short, now.Add(2*time.Minute))
	if stats.Entries != 0 || stats.Bytes != 0 {
		t.Fatal("shorter TTL did not expire entries")
	}
}

func TestPreviewCachePendingNotEvictedBySmallCache(t *testing.T) {
	var cache previewCache
	policy := settings.DefaultPreviews()
	policy.CacheEntries = 1
	now := time.Now()
	for i := range maxPendingPreviews + 1 {
		key := previewKey{file: uuid.NewString()}
		e := cache.acquire(key, now.Add(time.Duration(i)*time.Millisecond), policy)
		e.id = uuid.New()
		cache.release(key, e)
	}
	_, stats := cache.snapshot(policy, now)
	if stats.Pending != maxPendingPreviews || stats.Entries != 0 {
		t.Fatalf("pending jobs %+v", stats)
	}
	_, stats = cache.snapshot(policy, now.Add(11*time.Minute))
	if stats.Pending != 0 {
		t.Fatalf("pending expiry %+v", stats)
	}
}

func TestPreviewCacheConcurrentSnapshots(t *testing.T) {
	var cache previewCache
	var group sync.WaitGroup
	for i := range 10 {
		group.Go(func() {
			policy := settings.DefaultPreviews()
			key := previewKey{file: uuid.NewString()}
			for n := range 40 {
				policy.Revision = int64(n + 1)
				policy.CacheEpoch = int64(n / 7)
				e := cache.acquire(key, time.Now(), policy)
				e.id = uuid.New()
				cache.remember(key, e, previewVariant{width: 128 + i}, []byte{1}, policy.CacheEpoch)
				cache.lookup(e, previewVariant{width: 128 + i}, true)
				cache.snapshot(policy, time.Now())
				cache.release(key, e)
			}
		})
	}
	group.Wait()
}

type stalledPreviewRepo struct {
	*fakeRepo
	started chan struct{}
	resume  chan struct{}
}

func (r *stalledPreviewRepo) Get(ctx context.Context, id uuid.UUID) (*jobs.Job, error) {
	select {
	case r.started <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-r.resume:
		return r.fakeRepo.Get(ctx, id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestDynamicPreviewWaitersReleaseWorkSlots(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	n := cap(previewRequests)
	blocked := &stalledPreviewRepo{repo, make(chan struct{}, n), make(chan struct{})}
	srv.repo = blocked
	h := srv.Routes()
	results := make(chan int, n)
	var once sync.Once
	unblock := func() { once.Do(func() { close(blocked.resume) }) }
	defer unblock()
	for range n {
		go func() { results <- previewRequest(h, e.ID, "?wait=10").Code }()
	}
	timer := time.NewTimer(4 * time.Second)
	defer timer.Stop()
	for range n {
		select {
		case <-blocked.started:
		case <-timer.C:
			t.Fatal("worker polling stalled admission")
		}
	}
	if len(previewSlots) != 0 || len(repeatSlots) != 0 {
		t.Fatal("polling retained work capacity")
	}
	if r := previewRequest(h, e.ID, ""); r.Code != 429 || r.Header().Get("Retry-After") != "1" {
		t.Fatalf("unbounded intake %d", r.Code)
	}
	unblock()
	for range n {
		if code := <-results; code != 200 {
			t.Errorf("result %d", code)
		}
	}
	if repo.preAdmitCalls != 2 || len(previewSlots) != 0 || len(previewRequests) != 0 {
		t.Fatalf("duplicate work or leaked slot: %d", repo.preAdmitCalls)
	}
}

func TestDynamicPreviewBusyAfterAdmissionKeepsJob(t *testing.T) {
	srv, repo, _, e := previewFixture(t)
	blocked := &stalledPreviewRepo{repo, make(chan struct{}, 2), make(chan struct{})}
	srv.repo = blocked
	h := srv.Routes()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- previewRequest(h, e.ID, "") }()
	select {
	case <-blocked.started:
	case <-time.After(2 * time.Second):
		close(blocked.resume)
		t.Fatal("did not reach poll")
	}
	for range cap(previewSlots) {
		previewSlots <- struct{}{}
	}
	close(blocked.resume)
	r := <-result
	for range cap(previewSlots) {
		<-previewSlots
	}
	if r.Code != 202 || r.Header().Get("Location") != "/v1/jobs/"+repo.createdID.String() {
		t.Fatalf("missing handoff %d %v", r.Code, r.Header())
	}
	if next := previewRequest(h, e.ID, ""); next.Code != 200 || repo.preAdmitCalls != 2 {
		t.Fatalf("retry %d, quota checks %d", next.Code, repo.preAdmitCalls)
	}
}

func TestPreviewSlotQueueCancellation(t *testing.T) {
	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan bool, 1)
	go func() { result <- takePreviewSlot(ctx, slots) }()
	cancel()
	if <-result || len(slots) != 1 {
		t.Fatal("canceled work consumed a slot")
	}
	go func() { result <- takePreviewSlot(t.Context(), slots) }()
	<-slots
	if !<-result || len(slots) != 1 {
		t.Fatal("waiter missed available slot")
	}
}
