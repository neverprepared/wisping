// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package hist

import (
	"bytes"
	"encoding/binary"
	"math"
	"math/rand"
	"sort"
	"testing"
)

func TestBucketIsMonotonicAndBounded(t *testing.T) {
	prev := Bucket(1)
	for _, v := range []uint32{2, 3, 10, 999, 1000, 20_000, 3_000_000, math.MaxUint32} {
		b := Bucket(v)
		if b < prev {
			t.Fatalf("Bucket(%d) = %d is below the previous bucket %d", v, b, prev)
		}
		prev = b
	}
	if Bucket(0) != 0 || Bucket(1) != 0 {
		t.Fatalf("Bucket(0), Bucket(1) = %d, %d; want 0, 0", Bucket(0), Bucket(1))
	}
	if got := Bucket(math.MaxUint32); got != MaxBucket {
		t.Fatalf("Bucket(MaxUint32) = %d, want MaxBucket %d", got, MaxBucket)
	}
}

func TestMidpointErrorBound(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 100_000; i++ {
		v := uint32(1 + rng.Int63n(4_000_000_000))
		mid := Mid(Bucket(v))
		if rel := math.Abs(mid-float64(v)) / float64(v); rel > 0.011 {
			t.Fatalf("value %d reads back as %.1f, off by %.2f%%", v, mid, rel*100)
		}
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	h := New()
	for _, v := range []uint32{1, 1, 150, 20_000, 20_050, 20_100, 4_000_000_000} {
		h.Add(v)
	}
	got, err := Decode(h.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if got.Count() != 7 {
		t.Fatalf("Count = %d, want 7", got.Count())
	}
	if !bytes.Equal(got.Encode(), h.Encode()) {
		t.Fatal("re-encoding a decoded histogram changed its bytes")
	}
}

func TestEmptyHistogram(t *testing.T) {
	h := New()
	if len(h.Encode()) != 0 {
		t.Fatalf("empty histogram encodes to %d bytes, want 0", len(h.Encode()))
	}
	got, err := Decode(nil)
	if err != nil || got.Count() != 0 {
		t.Fatalf("Decode(nil) = count %d, err %v", got.Count(), err)
	}
	if q := h.Quantiles(21, 0, 0); q != nil {
		t.Fatalf("Quantiles of empty histogram = %v, want nil", q)
	}
}

func TestMergeEqualsAddingEverything(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	a, b, all := New(), New(), New()
	for i := 0; i < 5000; i++ {
		v := uint32(1000 + rng.Intn(50_000))
		all.Add(v)
		if i%2 == 0 {
			a.Add(v)
		} else {
			b.Add(v)
		}
	}
	a.Merge(b)
	if !bytes.Equal(a.Encode(), all.Encode()) {
		t.Fatal("merged histogram differs from one built from all values")
	}
}

func TestQuantilesMatchSortedSamples(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	const n = 2400
	samples := make([]uint32, n)
	h := New()
	for i := range samples {
		v := uint32(math.Exp(rng.NormFloat64()*0.3 + math.Log(20_000)))
		samples[i] = v
		h.Add(v)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	min, max := samples[0], samples[n-1]

	q := h.Quantiles(21, min, max)
	if len(q) != 21 {
		t.Fatalf("len = %d, want 21", len(q))
	}
	if q[0] != min || q[20] != max {
		t.Fatalf("ends = %d, %d; want the exact min %d and max %d", q[0], q[20], min, max)
	}
	for i := 1; i < 20; i++ {
		want := type7(samples, float64(i)/20)
		if rel := math.Abs(float64(q[i])-want) / want; rel > 0.021 {
			t.Errorf("quantile %d/20 = %d, want %.0f within 2.1%% (off by %.2f%%)", i, q[i], want, rel*100)
		}
		if q[i] < q[i-1] {
			t.Errorf("quantiles not ascending at %d: %d after %d", i, q[i], q[i-1])
		}
	}
}

func TestDecodeRejectsCorruptInput(t *testing.T) {
	cases := map[string][]byte{
		"index without count": {0x05},
		"zero count":          {0x05, 0x00},
		"repeated bucket":     {0x05, 0x01, 0x00, 0x01},
		"index beyond range":  {0xff, 0xff, 0x03, 0x01},
		"unterminated varint": {0x80},
		"count overflow": binary.AppendUvarint(binary.AppendUvarint(
			binary.AppendUvarint(binary.AppendUvarint(nil, 0), math.MaxUint64), 1), 1),
	}
	for name, blob := range cases {
		if _, err := Decode(blob); err == nil {
			t.Errorf("%s: Decode succeeded, want an error", name)
		}
	}
}

func TestQuantilesClampToMinMax(t *testing.T) {
	h := New()
	for i := 0; i < 500; i++ {
		h.Add(20_000)
	}
	mid := uint32(Mid(Bucket(20_000)))
	for name, r := range map[string][2]uint32{
		"hi below midpoint": {mid - 100, mid - 50},
		"lo above midpoint": {mid + 50, mid + 100},
	} {
		q := h.Quantiles(21, r[0], r[1])
		if len(q) != 21 {
			t.Fatalf("%s: len = %d, want 21", name, len(q))
		}
		for i, v := range q {
			if v < r[0] || v > r[1] {
				t.Errorf("%s: quantile %d = %d outside [%d, %d]", name, i, v, r[0], r[1])
			}
		}
	}
}

func TestQuantilesNeedAtLeastTwoPoints(t *testing.T) {
	h := New()
	h.Add(100)
	for _, n := range []int{1, 0, -1} {
		if q := h.Quantiles(n, 100, 100); q != nil {
			t.Errorf("Quantiles(%d) = %v, want nil", n, q)
		}
	}
}

// type7 is the Hyndman-Fan type 7 quantile of sorted samples at p in [0, 1].
func type7(sorted []uint32, p float64) float64 {
	h := p * float64(len(sorted)-1)
	lo := int(math.Floor(h))
	if lo >= len(sorted)-1 {
		return float64(sorted[len(sorted)-1])
	}
	return float64(sorted[lo]) + (h-float64(lo))*(float64(sorted[lo+1])-float64(sorted[lo]))
}

func TestQuantilesInterpolateSmallSamples(t *testing.T) {
	cases := []struct {
		name    string
		samples []uint32
		q       int     // index into 21 quantiles
		want    float64 // type 7 over the samples
	}{
		{"two samples, median", []uint32{1000, 100_000}, 10, 50_500},
		{"3 x 10ms + 50ms, quantile 18", []uint32{10_000, 10_000, 10_000, 50_000}, 18, 38_000},
	}
	for _, c := range cases {
		h := New()
		for _, v := range c.samples {
			h.Add(v)
		}
		sorted := append([]uint32(nil), c.samples...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
		if ref := type7(sorted, float64(c.q)/20); math.Abs(ref-c.want) > 0.5 {
			t.Fatalf("%s: reference type 7 = %.1f, test expects %.1f", c.name, ref, c.want)
		}
		q := h.Quantiles(21, sorted[0], sorted[len(sorted)-1])
		if rel := math.Abs(float64(q[c.q])-c.want) / c.want; rel > 0.02 {
			t.Errorf("%s: quantile %d/20 = %d, want %.0f within 2%% (off by %.2f%%)", c.name, c.q, q[c.q], c.want, rel*100)
		}
		for i := 1; i < len(q); i++ {
			if q[i] < q[i-1] {
				t.Errorf("%s: quantiles not ascending at %d: %d after %d", c.name, i, q[i], q[i-1])
			}
		}
	}
}

func TestQuantilesSingleSample(t *testing.T) {
	h := New()
	h.Add(20_000)
	q := h.Quantiles(21, 20_000, 20_000)
	if len(q) != 21 {
		t.Fatalf("len = %d, want 21", len(q))
	}
	for i, v := range q {
		if v != 20_000 {
			t.Errorf("quantile %d = %d, want 20000", i, v)
		}
	}
}
