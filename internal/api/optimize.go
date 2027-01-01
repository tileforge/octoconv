package api

import (
	"context"
	"errors"

	"github.com/google/uuid"
)

type optimizationSizes struct {
	InputBytes  int64 `json:"input_bytes"`
	OutputBytes int64 `json:"output_bytes"`
	SavedBytes  int64 `json:"saved_bytes"`
	Unchanged   bool  `json:"unchanged"`
}

// Sizes come from the retained input and the verified primary output.
// Only load input metadata after the status handler authorizes the job.
func (s *Server) optimizationStats(ctx context.Context, id uuid.UUID, output int64) (optimizationSizes, error) {
	repo, ok := s.repo.(archiveInputs)
	if !ok {
		return optimizationSizes{}, errors.New("input metadata unavailable")
	}
	in, err := repo.Inputs(ctx, id)
	if err != nil {
		return optimizationSizes{}, err
	}
	if len(in) != 1 || output < 1 || in[0].SizeBytes < output {
		return optimizationSizes{}, errors.New("inconsistent optimization sizes")
	}
	size := in[0].SizeBytes
	return optimizationSizes{InputBytes: size, OutputBytes: output, SavedBytes: size - output, Unchanged: size == output}, nil
}
