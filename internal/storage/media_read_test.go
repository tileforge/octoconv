package storage

import (
	"net/url"
	"testing"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

func TestPresignMediaRead(t *testing.T) {
	mc, err := minio.New("files.example:19100", &minio.Options{
		Creds: credentials.NewStaticV4("key", "secret", ""), Region: "us-east-1", Secure: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	client := &Client{mc: mc, bucket: "octoconv"}
	key := "uploads/123/0-Запись 01.wav"
	raw, err := client.PresignMediaRead(t.Context(), key, "audio/wav", 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(raw)
	if err != nil || link.Scheme != "https" || link.Host != "files.example:19100" || link.Path != "/octoconv/"+key {
		t.Fatal("unexpected media link destination")
	}
	q := link.Query()
	if q.Get("response-content-type") != "audio/wav" || q.Get("response-content-disposition") != "attachment" ||
		q.Get("response-cache-control") != "private, no-store" || q.Get("X-Amz-Expires") != "180" ||
		q.Get("X-Amz-SignedHeaders") != "host" || q.Get("X-Amz-Signature") == "" {
		t.Fatal("unexpected media response overrides, lifetime or range restrictions")
	}
}
