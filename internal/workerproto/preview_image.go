package workerproto

import (
	"bytes"
	"encoding/binary"
	"image/png"

	"github.com/tileforge/octoconv/workerpreview/spec"
	"golang.org/x/image/webp"
)

func validPreview(data []byte, v spec.Variant) bool {
	if v.Size < 64 || v.Size > spec.MaxEdge {
		return false
	}
	if v.Format == "png" && !v.Animated {
		cfg, err := png.DecodeConfig(bytes.NewReader(data))
		if err != nil || cfg.Width != v.Size || cfg.Height != v.Size {
			return false
		}
		r := bytes.NewReader(data)
		_, err = png.Decode(r)
		return err == nil && r.Len() == 0
	}
	if v.Format != "webp" || len(data) < 20 || string(data[:4]) != "RIFF" || int(binary.LittleEndian.Uint32(data[4:8])) != len(data)-8 || string(data[8:12]) != "WEBP" {
		return false
	}
	if v.Animated {
		return v.Size == spec.MotionEdge && validClip(data[12:])
	}
	return validVP8L(data[12:], v.Size)
}

// Workers encode a single lossless image per still or animation frame.
func validVP8L(chunk []byte, size int) bool {
	if len(chunk) < 13 || string(chunk[:4]) != "VP8L" {
		return false
	}
	length := int(binary.LittleEndian.Uint32(chunk[4:8]))
	if length < 5 || length+length%2 != len(chunk)-8 {
		return false
	}
	header := []byte("RIFF0000WEBP")
	binary.LittleEndian.PutUint32(header[4:8], uint32(4+len(chunk)))
	data := append(header, chunk...)
	cfg, err := webp.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != size || cfg.Height != size {
		return false
	}
	_, err = webp.Decode(bytes.NewReader(data))
	return err == nil
}

func uint24(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 }

func validClip(chunks []byte) bool {
	frames := 0
	for i := 0; len(chunks) > 0; i++ {
		if len(chunks) < 8 {
			return false
		}
		name := string(chunks[:4])
		n := int(binary.LittleEndian.Uint32(chunks[4:8]))
		if n < 0 || n > len(chunks)-8 || n+n%2 > len(chunks)-8 {
			return false
		}
		data := chunks[8 : 8+n]
		chunks = chunks[8+n+n%2:]
		switch i {
		case 0:
			if name != "VP8X" || n != 10 || data[0]&2 == 0 || uint24(data[4:])+1 != spec.MotionEdge || uint24(data[7:])+1 != spec.MotionEdge {
				return false
			}
		case 1:
			if name != "ANIM" || n != 6 {
				return false
			}
		default:
			if name != "ANMF" || n < 16 || frames >= 12 || uint24(data) != 0 || uint24(data[3:]) != 0 ||
				uint24(data[6:])+1 != spec.MotionEdge || uint24(data[9:])+1 != spec.MotionEdge || uint24(data[12:]) != 167 ||
				!validVP8L(data[16:], spec.MotionEdge) {
				return false
			}
			frames++
		}
	}
	return frames >= 2
}
