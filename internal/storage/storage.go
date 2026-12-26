// Package storage wraps the S3-compatible object store (MinIO) used to hold
// uploaded inputs and converted outputs.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"

	"github.com/tileforge/octoconv/internal/envcfg"
)

// ErrNotFound is returned when Copy or ObjectSize names an object that is not in the bucket.
var ErrNotFound = errors.New("object not found")

const UploadPartThreads = 4

// Client is a thin wrapper over the MinIO SDK bound to a single bucket.
type Client struct {
	mc     *minio.Client
	bucket string
}

// New builds a storage client from S3_* environment variables and verifies the
// configured bucket exists.
func New(ctx context.Context) (*Client, error) {
	endpoint := os.Getenv("S3_ENDPOINT")
	accessKey := os.Getenv("S3_ACCESS_KEY")
	secretKey := os.Getenv("S3_SECRET_KEY")
	bucket := os.Getenv("S3_BUCKET")
	useSSL, ok := envcfg.Bool("S3_USE_SSL", false)

	if endpoint == "" || accessKey == "" || secretKey == "" || bucket == "" {
		return nil, fmt.Errorf("S3_ENDPOINT, S3_ACCESS_KEY, S3_SECRET_KEY and S3_BUCKET must be set")
	}

	// New runs once at startup and every cmd/* caller already treats its
	// error as fatal, so returning an error here is the correct non-logging
	// way for internal/ to surface a misconfigured flag (CLAUDE.md) -- unlike
	// the two per-request callbackurl.go sites, which fall back silently
	// instead.
	if !ok {
		return nil, fmt.Errorf("S3_USE_SSL: unrecognized value %q (expected \"true\" or \"false\")", os.Getenv("S3_USE_SSL"))
	}

	mc, err := minio.New(endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(accessKey, secretKey, ""),
		Secure: useSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("init minio client: %w", err)
	}

	exists, err := mc.BucketExists(ctx, bucket)
	if err != nil {
		return nil, fmt.Errorf("check bucket %q: %w", bucket, err)
	}
	if !exists {
		return nil, fmt.Errorf("bucket %q does not exist", bucket)
	}

	return &Client{mc: mc, bucket: bucket}, nil
}

// Upload stores an object under key. If size is negative the object is streamed
// with an unknown length.
func (c *Client) Upload(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := c.mc.PutObject(ctx, c.bucket, key, r, size, minio.PutObjectOptions{
		ContentType: contentType,
		NumThreads:  uint(UploadPartThreads),
	})
	if err != nil {
		return fmt.Errorf("upload %q: %w", key, err)
	}
	return nil
}

// Download opens an object for reading. The caller must close the returned reader.
func (c *Client) Download(ctx context.Context, key string) (io.ReadCloser, error) {
	obj, err := c.mc.GetObject(ctx, c.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("download %q: %w", key, err)
	}
	// GetObject is lazy; probe with Stat so a missing object fails here rather
	// than on first Read.
	if _, err := obj.Stat(); err != nil {
		_ = obj.Close()
		return nil, fmt.Errorf("stat %q: %w", key, err)
	}
	return obj, nil
}

// ObjectExists probes input availability without treating a storage outage as expiry.
func (c *Client) ObjectExists(ctx context.Context, key string) (bool, error) {
	_, err := c.mc.StatObject(ctx, c.bucket, key, minio.StatObjectOptions{})
	if err == nil {
		return true, nil
	}
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchKey", "NoSuchObject", "NotFound":
		return false, nil
	default:
		return false, fmt.Errorf("probe object: %w", err)
	}
}

// PresignGet returns a time-limited URL for downloading an object directly.
func (c *Client) PresignGet(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := c.mc.PresignedGetObject(ctx, c.bucket, key, ttl, nil)
	if err != nil {
		return "", fmt.Errorf("presign %q: %w", key, err)
	}
	return u.String(), nil
}

// PresignMediaRead binds the response type and disposition into the signed
// request. The Standalone proxy accepts only these GETs for retained uploads.
func (c *Client) PresignMediaRead(ctx context.Context, key, contentType string, ttl time.Duration) (string, error) {
	params := url.Values{
		"response-content-type":        {contentType},
		"response-content-disposition": {"attachment"},
		"response-cache-control":       {"private, no-store"},
	}
	link, err := c.mc.PresignedGetObject(ctx, c.bucket, key, ttl, params)
	if err != nil {
		return "", fmt.Errorf("sign media source: %w", err)
	}
	return link.String(), nil
}

// PresignPut returns a time-limited URL for uploading an object directly.
func (c *Client) PresignPut(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, err := c.mc.PresignedPutObject(ctx, c.bucket, key, ttl)
	if err != nil {
		return "", fmt.Errorf("presign put %q: %w", key, err)
	}
	return u.String(), nil
}

// Copy copies srcKey onto dstKey in the configured bucket.
func (c *Client) Copy(ctx context.Context, srcKey, dstKey string) error {
	_, err := c.mc.CopyObject(ctx,
		minio.CopyDestOptions{Bucket: c.bucket, Object: dstKey},
		minio.CopySrcOptions{Bucket: c.bucket, Object: srcKey},
	)
	if err != nil {
		if missingObject(err) {
			return ErrNotFound
		}
		return fmt.Errorf("copy %q: %w", dstKey, err)
	}
	return nil
}

// ObjectSize returns the stored size of key.
func (c *Client) ObjectSize(ctx context.Context, key string) (int64, error) {
	info, err := c.mc.StatObject(ctx, c.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if missingObject(err) {
			return 0, ErrNotFound
		}
		return 0, fmt.Errorf("stat %q: %w", key, err)
	}
	return info.Size, nil
}

// Remove deletes key. A missing object is not an error.
func (c *Client) Remove(ctx context.Context, key string) error {
	err := c.mc.RemoveObject(ctx, c.bucket, key, minio.RemoveObjectOptions{})
	if err != nil {
		if missingObject(err) {
			return nil
		}
		return fmt.Errorf("remove %q: %w", key, err)
	}
	return nil
}

func missingObject(err error) bool {
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchKey", "NoSuchObject", "NotFound":
		return true
	default:
		return false
	}
}

// STORAGE_TTL historically rounds down and clamps to at least a day.
// Only an explicit operator policy can turn a rule off.
func defaultDays(ttl time.Duration) int { return max(1, int(ttl/(24*time.Hour))) }

func retentionRules(uploads, results int) *lifecycle.Configuration {
	rule := func(prefix string, days int) lifecycle.Rule {
		status := "Enabled"
		if days == 0 {
			status = "Disabled"
		}
		return lifecycle.Rule{
			ID: "octoconv-" + prefix + "-ttl", Status: status,
			RuleFilter: lifecycle.Filter{Prefix: prefix + "/"},
			Expiration: lifecycle.Expiration{Days: lifecycle.ExpirationDays(max(days, 1))},
		}
	}
	cfg := lifecycle.NewConfiguration()
	cfg.Rules = []lifecycle.Rule{rule("uploads", uploads), rule("results", results)}
	return cfg
}

// CurrentRetention reads the two Core-owned rules. Missing expiration is
// equivalent to unlimited retention when checking for a shorter lifetime.
func (c *Client) CurrentRetention(ctx context.Context) (int, int, error) {
	cfg, err := c.mc.GetBucketLifecycle(ctx, c.bucket)
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchLifecycleConfiguration" {
			return 0, 0, nil
		}
		return 0, 0, err
	}
	return readRules(cfg)
}

func readRules(cfg *lifecycle.Configuration) (int, int, error) {
	days := map[string]int{}
	for _, rule := range cfg.Rules {
		prefix := rule.RuleFilter.Prefix
		if prefix == "" {
			prefix = rule.Prefix
		}
		_, duplicate := days[prefix]
		if duplicate || (prefix != "uploads/" && prefix != "results/") || rule.ID != "octoconv-"+strings.TrimSuffix(prefix, "/")+"-ttl" {
			return 0, 0, errors.New("unexpected bucket lifecycle rule")
		}
		n := int(rule.Expiration.Days)
		switch {
		case rule.Status == "Disabled":
			n = 0
		case rule.Status != "Enabled" || n < 1:
			return 0, 0, errors.New("unexpected bucket expiration")
		}
		days[prefix] = n
	}
	return days["uploads/"], days["results/"], nil
}

// Core owns the lifecycle document in its dedicated bucket.
func (c *Client) SetRetention(ctx context.Context, uploads, results int) error {
	return c.mc.SetBucketLifecycle(ctx, c.bucket, retentionRules(uploads, results))
}

// Ping is a lightweight, read-only probe of the configured bucket for the
// health endpoint (D-16). It never writes or reads object data.
func (c *Client) Ping(ctx context.Context) error {
	if _, err := c.mc.BucketExists(ctx, c.bucket); err != nil {
		return fmt.Errorf("ping bucket %q: %w", c.bucket, err)
	}
	return nil
}

// CheckBucket additionally checks presence without changing existing liveness probes.
func (c *Client) CheckBucket(ctx context.Context) error {
	exists, err := c.mc.BucketExists(ctx, c.bucket)
	if err != nil {
		return fmt.Errorf("ping bucket %q: %w", c.bucket, err)
	}
	if !exists {
		return errors.New("storage bucket missing")
	}
	return nil
}
