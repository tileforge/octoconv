package storage

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/tileforge/octoconv/internal/library"
)

func indexKey(client uuid.UUID) string { return "library-index/" + client.String() + ".json" }

// Obtain bytes and ETag in one GET. A separate stat could observe a
// different generation and authorize an overwrite of a concurrent edit.
func (c *Client) ReadLibraryIndex(ctx context.Context, client uuid.UUID) ([]byte, string, error) {
	core := minio.Core{Client: c.mc}
	body, info, _, err := core.GetObject(ctx, c.bucket, indexKey(client), minio.GetObjectOptions{})
	if err != nil {
		if missingObject(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, library.MaxIndexBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > library.MaxIndexBytes || info.ETag == "" || int64(len(data)) != info.Size {
		return nil, "", errors.New("invalid library index response")
	}
	return data, info.ETag, nil
}

func (c *Client) WriteLibraryIndex(ctx context.Context, client uuid.UUID, data []byte, etag string) (bool, error) {
	opts := minio.PutObjectOptions{ContentType: "application/json", DisableMultipart: true}
	if etag == "" {
		opts.SetMatchETagExcept("*")
	} else {
		opts.SetMatchETag(etag)
	}
	_, err := c.mc.PutObject(ctx, c.bucket, indexKey(client), bytes.NewReader(data), int64(len(data)), opts)
	if err != nil {
		switch minio.ToErrorResponse(err).Code {
		case "PreconditionFailed", "ConditionalRequestConflict":
			return false, nil
		}
		return false, err
	}
	return true, nil
}
