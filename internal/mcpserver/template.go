package mcpserver

import (
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"os"
	"path/filepath"
	"strings"
)

const templateLimit int64 = 50 << 20

func (in ConvertFileInput) templateFiles() ([]string, error) {
	if in.Operation != "template" {
		if in.DataPath != "" || len(in.ImagePaths) != 0 {
			return nil, errors.New("data_path and image_paths require operation template")
		}
		return nil, nil
	}
	if in.DataPath == "" || len(in.ImagePaths) > 12 {
		return nil, errors.New("template requires data_path and at most 12 image_paths")
	}
	files := make([]string, 0, len(in.ImagePaths)+1)
	for _, name := range append([]string{in.DataPath}, in.ImagePaths...) {
		p, err := sanitizeInputPath(name)
		if err != nil {
			return nil, err
		}
		files = append(files, p)
	}
	return files, nil
}

// Validate every part before sending the request and cap actual bytes read
// even if a file grows after the agent selects it.
func writeOrderedFile(w *multipart.Writer, src *os.File, left int64) (int64, error) {
	name := filepath.Base(src.Name())
	if strings.ContainsAny(name, "\r\n") {
		return 0, errors.New("invalid input filename")
	}
	part, err := w.CreateFormFile(formFieldFile, name)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(part, io.LimitReader(src, left+1))
	if err != nil {
		return 0, fmt.Errorf("read ordered input: %w", err)
	}
	if n > left {
		return 0, errors.New("combined files exceed the upload limit")
	}
	return left - n, nil
}

func writeTemplateParts(w *multipart.Writer, doc *os.File, paths []string) error {
	if len(paths) < 1 || len(paths) > 13 {
		return errors.New("invalid template attachments")
	}
	left, err := writeOrderedFile(w, doc, templateLimit)
	if err != nil {
		return err
	}
	for _, path := range paths {
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		left, err = writeOrderedFile(w, src, left)
		src.Close()
		if err != nil {
			return err
		}
	}
	return nil
}
