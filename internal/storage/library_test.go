package storage

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/tileforge/octoconv/internal/library"
)

// Run against a throwaway local MinIO bucket. No production credentials
// or configured OctoConv bucket are used here.
func TestLibraryStorage(t *testing.T) {
	endpoint := os.Getenv("OCTOCONV_LIBRARY_TEST_ENDPOINT")
	if endpoint == "" {
		t.Skip("set OCTOCONV_LIBRARY_TEST_ENDPOINT for a disposable MinIO")
	}
	if !strings.HasPrefix(endpoint, "127.0.0.1:") {
		t.Fatal("expected loopback test endpoint")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	mc, err := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4("test-library", os.Getenv("OCTOCONV_LIBRARY_TEST_SECRET"), ""), Secure: false})
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{mc: mc, bucket: "test-" + uuid.NewString()}
	if err = mc.MakeBucket(ctx, c.bucket, minio.MakeBucketOptions{}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for item := range mc.ListObjectsIter(ctx, c.bucket, minio.ListObjectsOptions{Recursive: true}) {
			if item.Err != nil {
				t.Error(item.Err)
				break
			}
			if err := c.Remove(ctx, item.Key); err != nil {
				t.Error(err)
			}
		}
		if err := mc.RemoveBucket(ctx, c.bucket); err != nil {
			t.Error(err)
		}
	}()
	client := uuid.New()
	check := func(etag string, value string, want bool) {
		t.Helper()
		ok, err := c.WriteLibraryIndex(ctx, client, []byte(value), etag)
		if err != nil || ok != want {
			t.Fatalf("conditional write ok=%t want=%t err=%v", ok, want, err)
		}
	}
	check("", "one", true)
	check("", "lost", false)
	data, etag, err := c.ReadLibraryIndex(ctx, client)
	if err != nil || string(data) != "one" || etag == "" {
		t.Fatalf("read %q, etag %q, err %v", data, etag, err)
	}
	check(etag, "two", true)
	check(etag, "lost", false)
	l := library.Library{Store: c, Client: uuid.New()}
	folder, err := l.CreateFolder(ctx, "Проект")
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.SaveRule(ctx, library.Rule{Name: "Book", Event: library.Source, Source: "md", Target: "epub", Operation: "convert", Enabled: true, FolderID: folder.ID})
	if err != nil {
		t.Fatal(err)
	}
	input := InputKey(uuid.New(), 0, "test.md")
	content := []byte("Пример")
	if err = c.Upload(ctx, input, bytes.NewReader(content), int64(len(content)), "text/plain"); err != nil {
		t.Fatal(err)
	}
	file, err := l.Add(ctx, library.Entry{Kind: library.Source, Format: "md", Name: "test.md", Size: int64(len(content)), FolderID: folder.ID}, func(dst string) error { return c.Copy(ctx, input, dst) })
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	if err := c.WalkLibraries(ctx, func(id uuid.UUID) bool {
		if id == l.Client {
			seen = true
		}
		return true
	}); err != nil || !seen {
		t.Fatalf("recovery scan did not find the library: %v", err)
	}
	// Two replicas may observe the same pending event through wakeup and scan.
	type result struct {
		run   library.Run
		found bool
		err   error
	}
	claims := make(chan result, 2)
	for range 2 {
		go func() { r, found, err := l.Claim(ctx); claims <- result{r, found, err} }()
	}
	a, b := <-claims, <-claims
	if a.err != nil || b.err != nil || a.found == b.found {
		t.Fatalf("expected exactly one claim: %+v %+v", a, b)
	}
	if !a.found {
		a = b
	}
	if err := l.Finish(ctx, a.run.ID, library.Submitted, "", uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if err = c.Remove(ctx, input); err != nil {
		t.Fatal(err)
	}
	reader, err := c.Download(ctx, l.Key(file.ID))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !bytes.Equal(got, content) {
		t.Fatal("copy not independent")
	}
	u, err := c.Usage(ctx)
	if err != nil || u.Library.Objects != 1 || u.Library.Bytes != file.Size {
		t.Fatalf("usage %+v, error %v", u, err)
	}
	if err = l.Delete(ctx, file.ID, file.Version); err != nil {
		t.Fatal(err)
	}
	if exists, err := c.ObjectExists(ctx, l.Key(file.ID)); err != nil || exists {
		t.Fatal("copy still present")
	}
}
