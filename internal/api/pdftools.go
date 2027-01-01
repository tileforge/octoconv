package api

import (
	"context"
	"mime/multipart"
	"path"

	"github.com/tileforge/octoconv/internal/convert"
	"github.com/tileforge/octoconv/internal/workerproto"
)

func (s *Server) pdfTools(ctx context.Context, source, target string) (workerproto.Match, bool, error) {
	if s.catalog == nil || !workerproto.PDFPair(source, target) || !s.previewBudgetFits(convert.EngineDocument) {
		return workerproto.Match{}, false, nil
	}
	m, ok, err := s.catalog.Lookup(ctx, convert.OperationPDF, source, target)
	return m, ok && m.MatchesPDF(), err
}

// Every part on an ordered port must satisfy the same signature and extension
// checks. TeX attachments instead use their original, distinct filenames.
func validOrderedPart(fh *multipart.FileHeader, format string) bool {
	ext := path.Ext(fh.Filename)
	if len(ext) < 2 || convert.NormalizeFormat(ext[1:]) != format {
		return false
	}
	file, err := fh.Open()
	if err != nil {
		return false
	}
	defer file.Close()
	if format == "step" || format == "dxf" {
		head, tail, err := convert.ReadCADWindows(file, fh.Size)
		if err != nil {
			return false
		}
		res := convert.SniffCADWindows(head, tail, fh.Size, format)
		return res.Format == format && res.Rejection == convert.CADRejectNone
	}
	detected, _, err := convert.Sniff(file)
	return err == nil && detected == format
}
