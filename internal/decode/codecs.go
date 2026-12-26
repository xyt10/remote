package decode

import "bytes"

// Kind tells which codec a keyframe is of: "h264", "hevc", "av1", "jpeg",
// or "" for none of them.
func Kind(b []byte) string {
	switch {
	case len(b) < 5:
	case b[0] == 0xff && b[1] == 0xd8:
		return "jpeg"
	case b[0] == 0x12 && b[1] == 0: // temporal delimiter
		return "av1"
	case b[0] == 0 && b[1] == 0 && (b[2] == 1 || b[2] == 0 && b[3] == 1):
		n := b[3:]
		if b[2] == 0 {
			n = b[4:]
		}
		// The first byte of HEVC's parameter sets, delimiter, SEI and
		// keyframes is of no use at the start of an H.264 one.
		if len(n) > 1 && n[1] == 1 {
			switch n[0] {
			case 0x40, 0x42, 0x44, 0x46, 0x4e, 0x26, 0x28, 0x2a:
				return "hevc"
			}
		}
		return "h264"
	}
	return ""
}

// parse reads the size of the pictures from a keyframe of any codec. HEVC
// and AV1 come only from hosts that send BT.709 in the usual range, so that
// is not looked up.
func parse(codec string, frame []byte) (SPS, bool) {
	switch codec {
	case "hevc":
		return parseHEVC(frame)
	case "av1":
		return parseAV1(frame)
	}
	return ParseSPS(frame)
}

// Keyframe tells whether a picture is one, and whether the parameter sets
// that are needed to start with it are there, too.
func Keyframe(codec string, b []byte) (key, complete bool) {
	if codec == "av1" {
		obus(b, func(typ byte, _, body []byte) {
			switch typ {
			case 1:
				key, complete = true, true
			case 3, 6: // frame header, frame
				if len(body) > 0 && body[0]&0xe0 == 0 { // shown for the first time, of type 0
					key = true
				}
			}
		})
		return key, complete
	}
	have := 0
	nals(b, func(n []byte) {
		if len(n) < 2 {
			return
		}
		switch t := n[0] >> 1 & 0x3f; {
		case t >= 16 && t <= 21:
			key = true
		case t >= 32 && t <= 34:
			have |= 1 << (t - 32)
		}
	})
	return key, have == 7
}

// ParameterSets brings what a container has in its header into the form it
// has in a stream.
func ParameterSets(codec string, b []byte) []byte {
	if codec == "av1" {
		if len(b) > 4 && b[0] == 0x81 { // av1C
			b = b[4:]
		}
		return b
	}
	if len(b) > 4 && b[0] == 0 && b[1] == 0 || len(b) < 23 {
		return b
	}
	// hvcC: arrays of a type each
	var out []byte
	n := int(b[22])
	b = b[23:]
	for ; n > 0 && len(b) >= 3; n-- {
		count := int(b[1])<<8 | int(b[2])
		b = b[3:]
		for ; count > 0 && len(b) >= 2; count-- {
			size := int(b[0])<<8 | int(b[1])
			if len(b) < 2+size {
				return out
			}
			out = append(append(out, 0, 0, 0, 1), b[2:2+size]...)
			b = b[2+size:]
		}
	}
	return out
}

func parseHEVC(frame []byte) (s SPS, ok bool) {
	nals(frame, func(n []byte) {
		if len(n) < 4 || n[0]>>1&0x3f != 33 || ok {
			return
		}
		r := &bits{b: unescape(n[2:])}
		r.u(4)
		layers := r.u(3)
		r.u(1)
		r.skip(96) // profile and level
		var profile, level [8]int
		for i := range layers {
			profile[i], level[i] = r.u(1), r.u(1)
		}
		if layers > 0 {
			r.skip(2 * (8 - layers))
		}
		for i := range layers {
			r.skip(88*profile[i] + 8*level[i])
		}
		r.ue()
		chroma := r.ue()
		if chroma == 3 {
			r.u(1)
		}
		s.CodedW, s.CodedH = r.ue(), r.ue()
		s.W, s.H = s.CodedW, s.CodedH
		if r.u(1) == 1 {
			ux, uy := 1, 1
			if chroma == 1 || chroma == 2 {
				ux = 2
			}
			if chroma == 1 {
				uy = 2
			}
			left, right, top, bottom := r.ue()*ux, r.ue()*ux, r.ue()*uy, r.ue()*uy
			s.CropX, s.CropY = left, top
			s.W -= left + right
			s.H -= top + bottom
		}
		ok = s.sane(r)
	})
	return s, ok
}

func parseAV1(frame []byte) (s SPS, ok bool) {
	obus(frame, func(typ byte, _, body []byte) {
		if typ != 1 || ok {
			return
		}
		r := &bits{b: body}
		r.u(4) // profile, still picture
		if r.u(1) == 1 {
			r.u(5)
		} else {
			model, delay := 0, 0
			if r.u(1) == 1 { // timing
				r.skip(64)
				if r.u(1) == 1 {
					r.ue()
				}
				if model = r.u(1); model == 1 {
					delay = r.u(5) + 1
					r.skip(42)
				}
			}
			display := r.u(1)
			for n := r.u(5); n >= 0 && !r.bad; n-- {
				r.skip(12)
				if r.u(5) > 7 {
					r.u(1)
				}
				if model == 1 && r.u(1) == 1 {
					r.skip(2*delay + 1)
				}
				if display == 1 && r.u(1) == 1 {
					r.skip(4)
				}
			}
		}
		wb, hb := r.u(4)+1, r.u(4)+1
		s.W, s.H = r.u(wb)+1, r.u(hb)+1
		s.CodedW, s.CodedH = s.W, s.H
		ok = s.sane(r)
	})
	return s, ok
}

func (s SPS) sane(r *bits) bool {
	return !r.bad && s.W > 0 && s.H > 0 && s.W <= 16384 && s.H <= 16384
}

func (r *bits) skip(n int) {
	if r.pos += n; r.pos > 8*len(r.b) {
		r.bad = true
	}
}

// obus calls f with every part of an AV1 frame: its type, all of it, and
// what is behind the header.
func obus(b []byte, f func(typ byte, whole, body []byte)) {
	for len(b) > 0 {
		at := 1
		if b[0]&4 != 0 {
			at = 2
		}
		if b[0]&2 == 0 { // no size: up to the end
			if at <= len(b) {
				f(b[0]>>3&15, b, b[at:])
			}
			return
		}
		size, shift := 0, 0
		for {
			if at >= len(b) || shift > 28 {
				return
			}
			c := b[at]
			at++
			size |= int(c&0x7f) << shift
			shift += 7
			if c&0x80 == 0 {
				break
			}
		}
		if size < 0 || size > len(b)-at {
			return
		}
		f(b[0]>>3&15, b[:at+size], b[at:at+size])
		b = b[at+size:]
	}
}

// codecName is for people.
func codecName(codec string) string {
	switch codec {
	case "hevc":
		return "HEVC"
	case "av1":
		return "AV1"
	}
	return "H.264"
}

// withoutDelimiter is an AV1 frame as it is in a file, where nothing marks
// its start.
func withoutDelimiter(b []byte) []byte { return bytes.TrimPrefix(b, []byte{0x12, 0}) }

// delimiterLast ends an HEVC picture with the delimiter that would open the
// next one. The decoder of Windows gives a picture only when it knows that
// nothing more belongs to it: otherwise it would be one behind.
func delimiterLast(b []byte) []byte {
	for _, code := range [][]byte{{0, 0, 0, 1, 0x46, 1}, {0, 0, 1, 0x46, 1}} {
		if bytes.HasPrefix(b, code) { // one of the encoder's: two in a row would be odd
			if i := bytes.Index(b[len(code):], []byte{0, 0, 1}); i >= 0 {
				b = b[len(code)+i:]
			}
			break
		}
	}
	return append(b[:len(b):len(b)], 0, 0, 0, 1, 0x46, 1, 0x50)
}
