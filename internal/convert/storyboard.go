package convert

import (
	"encoding/json"
	"errors"
	"math"
)

// OperationStoryboard belongs to the optional AV worker, not to the
// synchronous registry of legacy converters.
const OperationStoryboard = "storyboard"

// ParseStoryboardOpts validates the native JSON types before any upload.
func ParseStoryboardOpts(raw []byte) (map[string]any, error) {
	if err := checkStrictObject(raw); err != nil {
		return nil, err
	}
	var opts map[string]any
	if err := json.Unmarshal(raw, &opts); err != nil {
		return nil, err
	}
	for key, v := range opts {
		valid := false
		switch key {
		case "columns", "rows", "width":
			n, ok := v.(float64)
			low, high := 1.0, 6.0
			if key == "width" {
				low, high = 640, 2560
			}
			valid = ok && n == math.Trunc(n) && n >= low && n <= high
		case "timestamps":
			_, valid = v.(bool)
		case "selection":
			s, ok := v.(string)
			valid = ok && (s == "scene" || s == "interval" || s == "auto")
		}
		if !valid {
			return nil, errors.New("invalid storyboard option")
		}
	}
	return opts, nil
}
