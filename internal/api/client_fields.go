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

// Every mutation has exactly one field. Reject unknown or duplicate keys,
// trailing JSON and requests beyond the small-body limit.
func clientField(w http.ResponseWriter, r *http.Request, name string, into any) bool {
	r.Body = smallBodyReader(w, r.Body, smallBodyMaxBytes)
	dec := json.NewDecoder(r.Body)
	first, err := dec.Token()
	if err == nil && first == json.Delim('{') {
		key, err := dec.Token()
		if err == nil && key == name && dec.Decode(into) == nil {
			if last, err := dec.Token(); err == nil && last == json.Delim('}') && dec.Decode(new(any)) == io.EOF {
				return true
			}
		}
	}
	writeError(w, http.StatusBadRequest, errcode.InvalidRequest, "invalid JSON body")
	return false
}

func clientName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var name string
	if !clientField(w, r, "name", &name) {
		return "", false
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) != -1 {
		writeError(w, http.StatusUnprocessableEntity, errcode.InvalidRequest, "name must contain 1 to 80 printable characters")
		return "", false
	}
	return name, true
}
