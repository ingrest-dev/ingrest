package analytics

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
	"math"
	"slices"
)

const (
	hllP = 12
	hllM = 1 << hllP
)

type hll []byte

func newHLL() hll { return make(hll, hllM) }

func loadHLL(b []byte) (hll, error) {
	if len(b) != hllM {
		return nil, errors.New("invalid sketch size")
	}
	return hll(append([]byte(nil), b...)), nil
}

func mix(h uint64) uint64 {
	h ^= h >> 30
	h *= 0xbf58476d1ce4e5b9
	h ^= h >> 27
	h *= 0x94d049bb133111eb
	h ^= h >> 31
	return h
}

func hashKey(parts ...string) uint64 {
	f := fnv.New64a()
	for _, p := range parts {
		_, _ = f.Write([]byte(p))
		_, _ = f.Write([]byte{0})
	}
	return mix(f.Sum64())
}

func (h hll) add(x uint64) {
	idx := x >> (64 - hllP)
	w := x<<hllP | 1<<(hllP-1)
	rank := byte(1)
	for w&(1<<63) == 0 {
		rank++
		w <<= 1
	}
	if rank > h[idx] {
		h[idx] = rank
	}
}

func (h hll) merge(o hll) {
	for i, v := range o {
		if v > h[i] {
			h[i] = v
		}
	}
}

func (h hll) count() int64 {
	sum := 0.0
	zeros := 0
	for _, v := range h {
		sum += math.Ldexp(1, -int(v))
		if v == 0 {
			zeros++
		}
	}
	m := float64(hllM)
	est := 0.7213 / (1 + 1.079/m) * m * m / sum
	if est <= 2.5*m && zeros > 0 {
		est = m * math.Log(m/float64(zeros))
	}
	return int64(math.Round(est))
}

const (
	sparseMax = 2048
	sparseTag = 's'
)

type sketch struct {
	sparse map[uint64]struct{}
	dense  hll
}

func newSketch() *sketch { return &sketch{sparse: map[uint64]struct{}{}} }

func loadSketch(b []byte) (*sketch, error) {
	if len(b) == hllM {
		d, err := loadHLL(b)
		if err != nil {
			return nil, err
		}
		return &sketch{dense: d}, nil
	}
	if len(b) == 0 || b[0] != sparseTag || (len(b)-1)%8 != 0 {
		return nil, errors.New("invalid sketch")
	}
	s := newSketch()
	for i := 1; i < len(b); i += 8 {
		s.sparse[binary.BigEndian.Uint64(b[i:])] = struct{}{}
	}
	return s, nil
}

func (s *sketch) add(x uint64) {
	if s.dense != nil {
		s.dense.add(x)
		return
	}
	s.sparse[x] = struct{}{}
	if len(s.sparse) > sparseMax {
		s.densify()
	}
}

func (s *sketch) densify() {
	s.dense = newHLL()
	for x := range s.sparse {
		s.dense.add(x)
	}
	s.sparse = nil
}

func (s *sketch) merge(o *sketch) {
	if o.dense != nil {
		if s.dense == nil {
			s.densify()
		}
		s.dense.merge(o.dense)
		return
	}
	for x := range o.sparse {
		s.add(x)
	}
}

func (s *sketch) count() int64 {
	if s.dense != nil {
		return s.dense.count()
	}
	return int64(len(s.sparse))
}

func (s *sketch) bytes() []byte {
	if s.dense != nil {
		return s.dense
	}
	keys := make([]uint64, 0, len(s.sparse))
	for x := range s.sparse {
		keys = append(keys, x)
	}
	slices.Sort(keys)
	out := make([]byte, 1, 1+len(keys)*8)
	out[0] = sparseTag
	for _, x := range keys {
		out = binary.BigEndian.AppendUint64(out, x)
	}
	return out
}
