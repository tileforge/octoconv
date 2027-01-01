package convert

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

const (
	OperationPDF  = "pdf"
	MaxPDFInputs  = 32
	MaxPDFPages   = 5000
	MaxSplitPages = 200
)

type PDFOptions struct {
	Action string `json:"action"`
	Pages  string `json:"pages,omitempty"`
	Angle  int    `json:"angle,omitempty"`
}

var errPDFOptions = errors.New("invalid PDF action, input count, pages or output format")

func ParsePDFOptions(raw []byte, target string, count int) (PDFOptions, error) {
	var o PDFOptions
	if err := checkStrictObject(raw); err != nil {
		return o, errPDFOptions
	}
	fields := map[string]any{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return o, errPDFOptions
	}
	for k, v := range fields {
		switch k {
		case "action":
			o.Action, _ = v.(string)
		case "angle":
			if v != 90.0 && v != 180.0 && v != 270.0 {
				return o, errPDFOptions
			}
			o.Angle = int(v.(float64))
		case "pages":
			o.Pages, _ = v.(string)
			if o.Pages == "" {
				return o, errPDFOptions
			}
		default:
			return o, errPDFOptions
		}
	}
	if o.Action == "merge" {
		valid := target == "pdf" && count >= 2 && count <= MaxPDFInputs && len(fields) == 1
		if !valid {
			return o, errPDFOptions
		}
		return o, nil
	}
	if count != 1 {
		return o, errPDFOptions
	}
	pages, err := o.PageNumbers(MaxPDFPages)
	if err != nil {
		return o, err
	}
	switch o.Action {
	case "extract":
		if target != "pdf" || len(pages) == 0 || o.Angle != 0 {
			return o, errPDFOptions
		}
	case "rotate":
		if target != "pdf" || o.Angle == 0 {
			return o, errPDFOptions
		}
	case "split":
		if target != "zip" || len(pages) > MaxSplitPages || o.Angle != 0 {
			return o, errPDFOptions
		}
	default:
		return o, errPDFOptions
	}
	return o, nil
}

// Empty means all pages. Accept only increasing, disjoint, one-based ranges.
// Validate endpoints before expanding so a large number cannot drive allocation.
func (o PDFOptions) PageNumbers(total int) ([]int, error) {
	pages := []int{}
	if o.Pages == "" {
		return pages, nil
	}
	if len(o.Pages) > 1024 {
		return nil, errPDFOptions
	}
	last := 0
	for _, part := range strings.Split(o.Pages, ",") {
		a, b, ranged := strings.Cut(part, "-")
		start, err := strconv.Atoi(a)
		if err != nil || start <= last || strconv.Itoa(start) != a {
			return nil, errPDFOptions
		}
		end := start
		if ranged {
			end, err = strconv.Atoi(b)
			if err != nil || end < start || strconv.Itoa(end) != b {
				return nil, errPDFOptions
			}
		}
		if end > total || end > MaxPDFPages {
			return nil, errPDFOptions
		}
		for i := start; i <= end; i++ {
			pages = append(pages, i)
		}
		last = end
	}
	return pages, nil
}
