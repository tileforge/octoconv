// Package spec defines optional conversion previews for Worker Protocol v2.
package spec

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
)

const (
	MaxSizes   = 3
	MaxEdge    = 1280
	MotionEdge = 320
	MaxBytes   = 8 << 20
)

type Options struct {
	Enabled  bool   `json:"enabled"`
	Sizes    []int  `json:"sizes"`
	Format   string `json:"format"`
	Animated bool   `json:"animated,omitempty"`
}

type Plan struct {
	Options
	Links []string `json:"links"`
}

var ErrOptions = errors.New("invalid preview settings")

// Parse rejects unknown, duplicate and null fields before applying defaults.
func Parse(raw []byte) (Options, error) {
	var zero Options
	if len(raw) == 0 {
		return zero, nil
	}
	if len(raw) > 1024 {
		return zero, ErrOptions
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return zero, ErrOptions
	}
	o := Options{Format: "webp", Sizes: []int{128, 512, 1280}}
	fields := map[any]any{"enabled": &o.Enabled, "sizes": &o.Sizes, "format": &o.Format, "animated": &o.Animated}
	for d.More() {
		key, err := d.Token()
		if err != nil || fields[key] == nil {
			return zero, ErrOptions
		}
		var value json.RawMessage
		if d.Decode(&value) != nil || string(value) == "null" || json.Unmarshal(value, fields[key]) != nil {
			return zero, ErrOptions
		}
		delete(fields, key)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || d.Decode(new(any)) != io.EOF || fields["enabled"] != nil {
		return zero, ErrOptions
	}
	slices.Sort(o.Sizes)
	if !o.Valid() {
		return zero, ErrOptions
	}
	if !o.Enabled {
		return zero, nil
	}
	return o, nil
}

func (o Options) Valid() bool {
	if len(o.Sizes) < 1 || len(o.Sizes) > MaxSizes || (o.Format != "png" && o.Format != "webp") {
		return false
	}
	for i, s := range o.Sizes {
		if s < 64 || s > MaxEdge || (i > 0 && s <= o.Sizes[i-1]) {
			return false
		}
	}
	return true
}
