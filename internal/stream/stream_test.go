package stream

import (
	"bytes"
	"math/rand"
	"testing"
	"time"
)

func TestFECRecoversLoss(t *testing.T) {
	p := &Packetizer{FECPercent: 25}
	var r Reassembler
	now := time.Now()
	rng := rand.New(rand.NewSource(1))
	for id := uint32(0); id < 20; id++ {
		data := make([]byte, 5000+rng.Intn(40000))
		rng.Read(data)
		pkts, err := p.Packetize(&Frame{ID: id, Data: data, Flags: FlagKeyframe})
		if err != nil {
			t.Fatal(err)
		}
		// Drop up to `parity` shards (spread out).
		data0 := (len(data) + ShardSize - 1) / ShardSize
		parity := len(pkts) - data0
		drop := map[int]bool{}
		for len(drop) < parity {
			drop[rng.Intn(len(pkts))] = true
		}
		var got []*Frame
		for i, pkt := range pkts {
			if !drop[i] {
				got = append(got, r.Add(pkt, now).Frames...)
			}
		}
		if len(got) != 1 || !bytes.Equal(got[0].Data, data) || got[0].ID != id {
			t.Fatalf("frame %d not recovered (%d frames)", id, len(got))
		}
	}
	if s := r.Stats(); s.Recovered == 0 || s.Lost != 0 {
		t.Fatalf("stats %+v", s)
	}
}

func TestLostFrameSkipped(t *testing.T) {
	p := &Packetizer{}
	var r Reassembler
	now := time.Now()
	f0, _ := p.Packetize(&Frame{ID: 0, Data: make([]byte, 3000)})
	f1, _ := p.Packetize(&Frame{ID: 1, Data: make([]byte, 3000)})
	f2, _ := p.Packetize(&Frame{ID: 2, Data: make([]byte, 3000)})
	for _, pkt := range f0 {
		r.Add(pkt, now)
	}
	r.Add(f1[0], now) // frame 1 incomplete
	var res Result
	for _, pkt := range f2 {
		res = r.Add(pkt, now)
	}
	if res.Lost != 1 || len(res.Frames) != 1 || res.Frames[0].ID != 2 {
		t.Fatalf("res %+v", res)
	}
}

func TestInputParse(t *testing.T) {
	e, err := ParseInput([]byte{InputMouseRel, 0xff, 0xfe, 0x00, 0x05})
	if err != nil || e.X != -2 || e.Y != 5 {
		t.Fatal(e, err)
	}
}

func TestInputRoundTrip(t *testing.T) {
	for _, e := range []InputEvent{
		{Type: InputKey, Code: 125, Down: true},
		{Type: InputMouseRel, X: -7, Y: 12},
		{Type: InputMouseAbs, X: 65535, Y: 3},
		{Type: InputMouseBtn, Button: 2, Down: true},
		{Type: InputScroll, X: 0, Y: -120},
		{Type: InputGamepad, Pad: 1, Buttons: PadGuide | PadA, LX: -32768, LY: 5, RX: 6, RY: 32767, LT: 9, RT: 255},
		{Type: InputGamepadOff, Pad: 3},
		{Type: InputText, Text: "你好"},
	} {
		got, err := ReadInput(bytes.NewReader(AppendInput(nil, &e)))
		if err != nil || *got != e {
			t.Errorf("%+v became %+v, %v", e, got, err)
		}
	}
}

// Frames with more than 256 shards use the 16-bit Leopard codec, which has
// its own shard size rules.
func TestLargeFrames(t *testing.T) {
	p := &Packetizer{FECPercent: 20}
	var r Reassembler
	now := time.Now()
	rng := rand.New(rand.NewSource(2))
	for id, size := range []int{200_000, 240_000, 400_000, 1_500_000} {
		data := make([]byte, size)
		rng.Read(data)
		pkts, err := p.Packetize(&Frame{ID: uint32(id), Data: data, Flags: FlagKeyframe})
		if err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		var got []*Frame
		for i, pkt := range pkts {
			if i%7 != 3 { // lose about 14%
				got = append(got, r.Add(pkt, now).Frames...)
			}
		}
		if len(got) != 1 || !bytes.Equal(got[0].Data, data) {
			t.Fatalf("%d bytes: frame not recovered (%d frames)", size, len(got))
		}
	}
}
