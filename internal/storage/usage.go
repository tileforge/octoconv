package storage

import (
	"context"
	"fmt"
	"iter"
	"math"
	"time"

	"github.com/minio/minio-go/v7"
)

// Counts describe current objects, not historical job records or disk capacity.
// Per-prefix limits keep one busy category from hiding all the others.
const sampleLimit = 10000

type Total struct {
	Objects int   `json:"objects"`
	Bytes   int64 `json:"bytes,string"`
	Partial bool  `json:"partial"`
}

type Usage struct {
	Uploads   Total     `json:"uploads"`
	Results   Total     `json:"results"`
	Library   Total     `json:"library"`
	Attempts  Total     `json:"attempts"`
	SampledAt time.Time `json:"sampled_at"`
}

func countObjects(ctx context.Context, objects iter.Seq[minio.ObjectInfo]) (Total, error) {
	var result Total
	for object := range objects {
		if object.Err != nil {
			return Total{}, object.Err
		}
		if object.Size < 0 || object.Size > math.MaxInt64-result.Bytes {
			return Total{}, fmt.Errorf("invalid object size")
		}
		if result.Objects == sampleLimit {
			result.Partial = true
			break
		}
		result.Objects++
		result.Bytes += object.Size
	}
	if err := ctx.Err(); err != nil {
		return Total{}, err
	}
	return result, nil
}

func (c *Client) Usage(ctx context.Context) (Usage, error) {
	var usage Usage
	for prefix, total := range map[string]*Total{"uploads/": &usage.Uploads, "results/": &usage.Results, "attempts/": &usage.Attempts, "library/": &usage.Library} {
		var err error
		*total, err = countObjects(ctx, c.mc.ListObjectsIter(ctx, c.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}))
		if err != nil {
			return Usage{}, fmt.Errorf("list storage %s: %w", prefix, err)
		}
	}
	usage.SampledAt = time.Now().UTC()
	return usage, nil
}
