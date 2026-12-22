package api

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/tileforge/octoconv/internal/errcode"
)

// Each caller supplies a fresh set of required fields. Consuming each
// field once rejects duplicates, misspellings and accidental omissions.
func decodeClientFields(dec *json.Decoder, fields map[string]any) bool {
	first, err := dec.Token()
	if err != nil || first != json.Delim('{') {
		return false
	}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || dec.Decode(fields[name]) != nil {
			return false
		}
		delete(fields, name)
	}
	last, err := dec.Token()
	return err == nil && last == json.Delim('}') && len(fields) == 0 && dec.Decode(new(any)) == io.EOF
}

func clientField(w http.ResponseWriter, r *http.Request, fields map[string]any) bool {
	r.Body = smallBodyReader(w, r.Body, smallBodyMaxBytes)
	if decodeClientFields(json.NewDecoder(r.Body), fields) {
		return true
	}
	writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "invalid JSON body")
	return false
}

func clientName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var name string
	if !clientField(w, r, map[string]any{"name": &name}) {
		return "", false
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) != -1 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "name must contain 1 to 80 printable characters")
		return "", false
	}
	return name, true
}
