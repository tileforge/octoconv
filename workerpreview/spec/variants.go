package spec

type Variant struct {
	Ordinal      int
	Role, Format string
	Size         int
	Animated     bool
}

type Receipt struct {
	Ordinal  int    `json:"ordinal"`
	SHA256   string `json:"sha256"`
	ByteSize int    `json:"byte_size"`
}

func (o Options) Variants() []Variant {
	if !o.Enabled || !o.Valid() {
		return nil
	}
	var list []Variant
	for i, size := range o.Sizes {
		role := "thumbnail"
		if i == len(o.Sizes)-1 {
			role = "preview"
		}
		list = append(list, Variant{i + 1, role, o.Format, size, false})
	}
	if o.Animated {
		list = append(list, Variant{len(list) + 1, "preview", "webp", MotionEdge, true})
	}
	return list
}
