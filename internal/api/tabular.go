package api

import (
	"bytes"
	"encoding/binary"
	"io"

	"github.com/tileforge/octoconv/internal/convert"
)

// The admission check only reads bounded windows. The isolated parser
// validates records, column types and compressed file metadata.
func tableText(format string, prefix []byte, truncated bool) bool {
	prefix = bytes.TrimSpace(bytes.TrimPrefix(prefix, []byte{0xef, 0xbb, 0xbf}))
	if len(prefix) == 0 || !convert.LooksLikeTextFromPrefix(prefix) {
		return false
	}
	switch format {
	case "json":
		if prefix[0] != '[' {
			return false
		}
		rest := bytes.TrimSpace(prefix[1:])
		return len(rest) > 0 && rest[0] == '{'
	case "csv":
		return truncated || bytes.ContainsAny(prefix, "\r\n")
	}
	return false
}
func parquetFile(file io.ReaderAt, size int64) bool {
	if size < 12 {
		return false
	}
	var header [4]byte
	if _, err := file.ReadAt(header[:], 0); err != nil || string(header[:]) != "PAR1" {
		return false
	}
	ok, err := parquetFooter(file, size)
	return err == nil && ok
}

func parquetFooter(file io.ReaderAt, size int64) (bool, error) {
	var footer [8]byte
	if _, err := file.ReadAt(footer[:], size-8); err != nil {
		return false, err
	}
	n := int64(binary.LittleEndian.Uint32(footer[:4]))
	return string(footer[4:]) == "PAR1" && n > 0 && n <= size-12, nil
}
