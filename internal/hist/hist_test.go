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
		rank := int(float64(i)/20*float64(n-1) + 0.5)
		want := float64(samples[rank])
		if rel := math.Abs(float64(q[i])-want) / want; rel > 0.011 {
			t.Errorf("quantile %d/20 = %d, want %.0f within 1.1%% (off by %.2f%%)", i, q[i], want, rel*100)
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
