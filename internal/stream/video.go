package stream

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"

	"github.com/klauspost/reedsolomon"
)

// Datagram kinds.
const (
	KindVideo = 1
	KindAudio = 2
)

// Frame flags.
const (
	FlagKeyframe = 1 << 0
)

// ShardSize is the payload carried per video datagram. It keeps every
// datagram well below the 1232 byte QUIC packet size we use, and it is a
// multiple of 64: frames with more than 256 shards use the 16-bit Leopard
// codec, which only accepts such shard sizes.
const ShardSize = 1088

// videoHeader: kind(1) flags(1) frame(4) index(2) data(2) parity(2) len(4) pts(8)
const videoHeaderLen = 24

// MaxShards bounds the shards of one frame (reedsolomon limit is 256 total
// for the default 8-bit field, we use the 16-bit leopard codec beyond that).
const maxShards = 4096

// MinParity is the least number of parity shards per frame.
const MinParity = 2

// Frame is one encoded video frame or audio packet.
type Frame struct {
	ID    uint32
	Flags byte
	PTS   int64 // microseconds, host clock
	Data  []byte
}

// Packetizer splits frames into FEC protected datagrams.
type Packetizer struct {
	// FECPercent is the parity overhead (e.g. 20 = 20% extra shards).
	FECPercent int
	encs       map[[2]int]reedsolomon.Encoder
}

func encoderFor(cache map[[2]int]reedsolomon.Encoder, data, parity int) (reedsolomon.Encoder, error) {
	k := [2]int{data, parity}
	if e, ok := cache[k]; ok {
		return e, nil
	}
	e, err := reedsolomon.New(data, parity)
	if err != nil {
		return nil, err
	}
	if len(cache) > 64 {
		clear(cache)
	}
	cache[k] = e
	return e, nil
}

// Packetize returns the datagrams for f.
func (p *Packetizer) Packetize(f *Frame) ([][]byte, error) {
	if p.encs == nil {
		p.encs = map[[2]int]reedsolomon.Encoder{}
	}
	data := max(1, (len(f.Data)+ShardSize-1)/ShardSize)
	parity := 0
	if p.FECPercent > 0 {
		// Small frames get at least two parity shards: a percentage of one
		// or two shards would protect almost nothing.
		parity = max(MinParity, (data*p.FECPercent+99)/100)
	}
	if data+parity > maxShards {
		return nil, errors.New("frame too large")
	}
	shards := make([][]byte, data+parity)
	for i := range shards {
		pkt := make([]byte, videoHeaderLen+ShardSize)
		pkt[0] = KindVideo
		pkt[1] = f.Flags
		binary.BigEndian.PutUint32(pkt[2:], f.ID)
		binary.BigEndian.PutUint16(pkt[6:], uint16(i))
		binary.BigEndian.PutUint16(pkt[8:], uint16(data))
		binary.BigEndian.PutUint16(pkt[10:], uint16(parity))
		binary.BigEndian.PutUint32(pkt[12:], uint32(len(f.Data)))
		binary.BigEndian.PutUint64(pkt[16:], uint64(f.PTS))
		if i < data {
			copy(pkt[videoHeaderLen:], f.Data[min(len(f.Data), i*ShardSize):min(len(f.Data), (i+1)*ShardSize)])
		}
		shards[i] = pkt
	}
	if parity > 0 {
		enc, err := encoderFor(p.encs, data, parity)
		if err != nil {
			return nil, err
		}
		views := make([][]byte, len(shards))
		for i, s := range shards {
			views[i] = s[videoHeaderLen:]
		}
		if err := enc.Encode(views); err != nil {
			return nil, err
		}
	}
	return shards, nil
}

// EncodeAudio builds an audio datagram.
func EncodeAudio(f *Frame) []byte {
	pkt := make([]byte, 14+len(f.Data))
	pkt[0] = KindAudio
	pkt[1] = f.Flags
	binary.BigEndian.PutUint32(pkt[2:], f.ID)
	binary.BigEndian.PutUint64(pkt[6:], uint64(f.PTS))
	copy(pkt[14:], f.Data)
	return pkt
}

// DecodeAudio parses an audio datagram.
func DecodeAudio(pkt []byte) (*Frame, bool) {
	if len(pkt) < 14 || pkt[0] != KindAudio {
		return nil, false
	}
	return &Frame{
		Flags: pkt[1],
		ID:    binary.BigEndian.Uint32(pkt[2:]),
		PTS:   int64(binary.BigEndian.Uint64(pkt[6:])),
		Data:  pkt[14:],
	}, true
}

// ReassemblerStats counts what the reassembler saw.
type ReassemblerStats struct {
	Frames    uint64 // complete frames delivered
	Recovered uint64 // frames that needed FEC to complete
	Lost      uint64 // frames given up on
	Shards    uint64
	Bytes     uint64
}

type partial struct {
	flags    byte
	pts      int64
	size     int
	data     int
	parity   int
	shards   [][]byte
	have     int
	haveData int
	first    time.Time
}

// Reassembler rebuilds frames from datagrams, repairing losses with FEC.
// Frames are delivered in order; when a frame cannot be completed it is
// reported as lost and the caller should wait for (and request) a keyframe.
type Reassembler struct {
	// Timeout after which an incomplete frame is declared lost even if no
	// newer frame completed.
	Timeout time.Duration

	mu      sync.Mutex
	decs    map[[2]int]reedsolomon.Encoder
	pending map[uint32]*partial
	next    uint32 // next frame id to deliver
	started bool
	stats   ReassemblerStats
}

// Stats returns a copy of the counters.
func (r *Reassembler) Stats() ReassemblerStats {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stats
}

// Result of feeding a datagram.
type Result struct {
	Frames []*Frame // completed frames, in order
	Lost   int      // frames skipped since the last call
}

// Add processes one video datagram.
func (r *Reassembler) Add(pkt []byte, now time.Time) Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	var res Result
	if len(pkt) < videoHeaderLen || pkt[0] != KindVideo {
		return res
	}
	if r.pending == nil {
		r.pending = map[uint32]*partial{}
		r.decs = map[[2]int]reedsolomon.Encoder{}
	}
	id := binary.BigEndian.Uint32(pkt[2:])
	idx := int(binary.BigEndian.Uint16(pkt[6:]))
	data := int(binary.BigEndian.Uint16(pkt[8:]))
	parity := int(binary.BigEndian.Uint16(pkt[10:]))
	size := int(binary.BigEndian.Uint32(pkt[12:]))
	r.stats.Shards++
	r.stats.Bytes += uint64(len(pkt))
	if data == 0 || idx >= data+parity || size > data*ShardSize || len(pkt) != videoHeaderLen+ShardSize {
		return res
	}
	if !r.started {
		r.started = true
		r.next = id
	}
	if int32(id-r.next) < 0 {
		return res // old frame, already delivered or given up
	}
	if int32(id-r.next) > 1000 {
		// Huge jump (host restarted): resync.
		clear(r.pending)
		r.next = id
	}
	p := r.pending[id]
	if p == nil {
		p = &partial{flags: pkt[1], pts: int64(binary.BigEndian.Uint64(pkt[16:])), size: size, data: data, parity: parity, shards: make([][]byte, data+parity), first: now}
		r.pending[id] = p
	}
	if p.data != data || p.parity != parity || p.shards[idx] != nil || p.have >= p.data {
		return r.flush(now, res)
	}
	p.shards[idx] = append([]byte(nil), pkt[videoHeaderLen:]...)
	p.have++
	if idx < data {
		p.haveData++
	}
	return r.flush(now, res)
}

// Tick expires stale frames; call it periodically.
func (r *Reassembler) Tick(now time.Time) Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.flush(now, Result{})
}

// complete tries to rebuild a frame. Caller holds r.mu.
func (r *Reassembler) complete(p *partial) []byte {
	if p.have < p.data {
		return nil
	}
	if p.haveData < p.data {
		dec, err := encoderFor(r.decs, p.data, p.parity)
		if err != nil || dec.ReconstructData(p.shards) != nil {
			return nil
		}
		r.stats.Recovered++
	}
	out := make([]byte, 0, p.data*ShardSize)
	for i := 0; i < p.data; i++ {
		out = append(out, p.shards[i]...)
	}
	return out[:p.size]
}

func (r *Reassembler) flush(now time.Time, res Result) Result {
	timeout := r.Timeout
	if timeout == 0 {
		timeout = 150 * time.Millisecond
	}
	for {
		p := r.pending[r.next]
		if p != nil {
			if buf := r.complete(p); buf != nil {
				res.Frames = append(res.Frames, &Frame{ID: r.next, Flags: p.flags, PTS: p.pts, Data: buf})
				r.stats.Frames++
				delete(r.pending, r.next)
				r.next++
				continue
			}
		}
		// The next frame is incomplete. Give up on it if a later frame is
		// already complete or it has been waiting too long.
		giveUp := p != nil && now.Sub(p.first) > timeout
		if !giveUp {
			for id, q := range r.pending {
				if int32(id-r.next) > 0 && (q.have >= q.data || now.Sub(q.first) > timeout) {
					giveUp = true
					break
				}
			}
		}
		if !giveUp {
			return res
		}
		delete(r.pending, r.next)
		r.next++
		r.stats.Lost++
		res.Lost++
	}
}
