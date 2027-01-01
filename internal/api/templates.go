package api

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"mime/multipart"
	"path"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func (s *Server) templateWorker(ctx context.Context, source, target string) (workerproto.Match, bool, error) {
	if s.catalog == nil || !workerproto.TemplatePair(source, target) || !s.previewBudgetFits(convert.EngineDocument) {
		return workerproto.Match{}, false, nil
	}
	m, ok, err := s.catalog.Lookup(ctx, workerproto.TemplateOperation, source, target)
	return m, ok && m.MatchesTemplate(), err
}

func validTemplatePart(fh *multipart.FileHeader, format string) bool {
	if format != "json" {
		return format != "" && fh.Size <= workerproto.MaxTemplateImage && validOrderedPart(fh, format)
	}
	if convert.NormalizeFormat(path.Ext(fh.Filename)) != "json" || fh.Size > workerproto.MaxTemplateData {
		return false
	}
	file, err := fh.Open()
	if err != nil {
		return false
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, workerproto.MaxTemplateData+1))
	if err != nil || int64(len(raw)) != fh.Size {
		return false
	}
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{' && jsontext.Value(raw).IsValid()
}
