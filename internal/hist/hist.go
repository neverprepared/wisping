// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package hist is a mergeable histogram of latencies in microseconds.
//
// Bucket i covers [1.02^i, 1.02^(i+1)) microseconds, so reading a value back
// from its bucket's midpoint is accurate to about 1%. Two histograms merge
// exactly by adding counts, which quantile summaries cannot do.
package hist

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
)

var lnGamma = math.Log(1.02)

// MaxBucket is the bucket of the largest storable latency.
var MaxBucket = Bucket(math.MaxUint32)

// Bucket returns the index of the bucket holding a latency. Values of 0 and
// 1 microsecond share bucket 0.
func Bucket(us uint32) int {
	if us <= 1 {
		return 0
	}
	return int(math.Log(float64(us)) / lnGamma)
}

// Mid returns the geometric midpoint of bucket i, in microseconds.
func Mid(i int) float64 {
	return math.Exp((float64(i) + 0.5) * lnGamma)
}

// Hist counts latencies per bucket. The zero value is not usable; call New.
type Hist struct {
	counts map[int]uint64
	total  uint64
}

// New returns an empty histogram.
func New() *Hist {
	return &Hist{counts: map[int]uint64{}}
}

// Add records one latency.
func (h *Hist) Add(us uint32) {
	h.counts[Bucket(us)]++
	h.total++
}

// Count returns how many latencies have been recorded.
func (h *Hist) Count() uint64 {
	return h.total
}

// Merge adds every count in o to h. o is not modified.
func (h *Hist) Merge(o *Hist) {
	for i, c := range o.counts {
		h.counts[i] += c
	}
	h.total += o.total
}

func (h *Hist) indexes() []int {
	idx := make([]int, 0, len(h.counts))
	for i := range h.counts {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	return idx
}

// Encode returns the histogram as pairs of unsigned varints, one pair per
// non-empty bucket in ascending order: the bucket index as a delta from the
// previous pair's index (the first is the index itself), then the count.
// An empty histogram encodes to zero bytes.
func (h *Hist) Encode() []byte {
	idx := h.indexes()
	buf := make([]byte, 0, len(idx)*3)
	prev := 0
	for _, i := range idx {
		buf = binary.AppendUvarint(buf, uint64(i-prev))
		buf = binary.AppendUvarint(buf, h.counts[i])
		prev = i
	}
	return buf
}

// Decode parses the output of Encode.
func Decode(b []byte) (*Hist, error) {
	h := New()
	index := 0
	first := true
	for len(b) > 0 {
		delta, n := binary.Uvarint(b)
		if n <= 0 {
			return nil, errors.New("hist: truncated bucket index")
		}
		b = b[n:]
		count, m := binary.Uvarint(b)
		if m <= 0 {
			return nil, errors.New("hist: truncated bucket count")
		}
		b = b[m:]
		if count == 0 {
			return nil, errors.New("hist: bucket with zero count")
		}
		if !first && delta == 0 {
			return nil, errors.New("hist: bucket repeated")
		}
		if delta > uint64(MaxBucket) || index+int(delta) > MaxBucket {
			return nil, errors.New("hist: bucket index out of range")
		}
		if count > math.MaxUint64-h.total {
			return nil, errors.New("hist: count overflow")
		}
		index += int(delta)
		h.counts[index] = count
		h.total += count
		first = false
	}
	return h, nil
}

// Quantiles returns n values at evenly spaced positions 0, 1/(n-1), ... 1 of
// the recorded distribution. The first is min and the last is max, which the
// caller supplies because the histogram only knows them to within a bucket.
// Values in between are bucket midpoints clamped to [min, max]. It returns
// nil for an empty histogram or n < 2.
func (h *Hist) Quantiles(n int, min, max uint32) []uint32 {
	if h.total == 0 || n < 2 {
		return nil
	}
	out := make([]uint32, n)
	out[0], out[n-1] = min, max

	idx := h.indexes()
	pos := 0                 // position in idx
	seen := h.counts[idx[0]] // samples in buckets idx[0..pos]
	for q := 1; q < n-1; q++ {
		rank := uint64(float64(q)/float64(n-1)*float64(h.total-1) + 0.5)
		for seen <= rank {
			pos++
			seen += h.counts[idx[pos]]
		}
		v := math.Round(Mid(idx[pos]))
		v = math.Max(v, float64(min))
		v = math.Min(v, float64(max))
		out[q] = uint32(v)
	}
	return out
}
