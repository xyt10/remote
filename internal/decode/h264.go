package decode

// nals calls f with every NAL unit of an Annex B frame, without start codes.
func nals(b []byte, f func([]byte)) {
	start := -1
	for i := 0; i+2 < len(b); {
		if b[i+2] > 1 {
			i += 3
			continue
		}
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				f(trimZeros(b[start:i]))
			}
			start = i + 3
			i += 3
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		f(trimZeros(b[start:]))
	}
}

func trimZeros(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// SPS is what the sequence parameter set says about the pictures.
type SPS struct {
	Profile, Compat, Level byte
	CodedW, CodedH         int
	W, H                   int // what is to be shown
	CropX, CropY           int
	Full, BT601            bool
}

// ParseSPS finds the sequence parameter set in a frame and reads it.
func ParseSPS(frame []byte) (s SPS, ok bool) {
	nals(frame, func(n []byte) {
		if len(n) > 4 && n[0]&0x1f == 7 && !ok {
			s, ok = readSPS(n)
		}
	})
	return s, ok
}

type bits struct {
	b   []byte
	pos int
	bad bool
}

func (r *bits) u(n int) (v int) {
	for ; n > 0; n-- {
		if r.pos >= 8*len(r.b) {
			r.bad = true
			return 0
		}
		v = v<<1 | int(r.b[r.pos/8]>>(7-r.pos%8))&1
		r.pos++
	}
	return v
}

func (r *bits) ue() int {
	n := 0
	for r.u(1) == 0 && !r.bad {
		if n++; n > 31 {
			r.bad = true
			return 0
		}
	}
	return 1<<n - 1 + r.u(n)
}

func (r *bits) se() int {
	v := r.ue()
	if v&1 == 1 {
		return (v + 1) / 2
	}
	return -v / 2
}

// unescape removes the emulation prevention.
func unescape(n []byte) []byte {
	raw := make([]byte, 0, len(n))
	zeros := 0
	for _, b := range n {
		if zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		raw = append(raw, b)
	}
	return raw
}

func readSPS(n []byte) (s SPS, ok bool) {
	r := &bits{b: unescape(n[1:])}
	s.Profile, s.Compat, s.Level = byte(r.u(8)), byte(r.u(8)), byte(r.u(8))
	r.ue()
	chroma := 1
	switch s.Profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		if chroma = r.ue(); chroma == 3 {
			r.u(1)
		}
		r.ue()
		r.ue()
		r.u(1)
		if r.u(1) == 1 { // scaling lists
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for i := 0; i < lists; i++ {
				if r.u(1) == 0 {
					continue
				}
				size := 16
				if i >= 6 {
					size = 64
				}
				last, next := 8, 8
				for j := 0; j < size && !r.bad; j++ {
					if next != 0 {
						next = (last + r.se() + 256) % 256
					}
					if next != 0 {
						last = next
					}
				}
			}
		}
	}
	r.ue() // frame number
	switch r.ue() {
	case 0:
		r.ue()
	case 1:
		r.u(1)
		r.se()
		r.se()
		for i := r.ue(); i > 0 && !r.bad; i-- {
			r.se()
		}
	}
	r.ue()
	r.u(1)
	mbW, mapH := r.ue()+1, r.ue()+1
	frameOnly := r.u(1)
	if frameOnly == 0 {
		r.u(1)
	}
	r.u(1)
	s.CodedW, s.CodedH = mbW*16, mapH*16*(2-frameOnly)
	s.W, s.H = s.CodedW, s.CodedH
	if r.u(1) == 1 { // cropping, in units of two pixels
		ux, uy := 2, 2*(2-frameOnly)
		if chroma == 0 || chroma == 3 {
			ux, uy = 1, 2-frameOnly
		} else if chroma == 2 {
			uy = 2 - frameOnly
		}
		l, rt, t, b := r.ue()*ux, r.ue()*ux, r.ue()*uy, r.ue()*uy
		s.CropX, s.CropY = l, t
		s.W -= l + rt
		s.H -= t + b
	}
	// Our hosts tag BT.709; what older ones send without a tag is BT.601.
	s.BT601 = true
	if r.u(1) == 1 { // video usability information
		if r.u(1) == 1 && r.u(8) == 255 {
			r.u(32)
		}
		if r.u(1) == 1 {
			r.u(1)
		}
		if r.u(1) == 1 {
			r.u(3)
			s.Full = r.u(1) == 1
			if r.u(1) == 1 {
				r.u(16)
				m := r.u(8)
				s.BT601 = m != 1
			}
		}
	}
	return s, s.sane(r)
}
