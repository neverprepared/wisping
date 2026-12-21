// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"bytes"
	"math"
	"testing"
	"time"
)

func TestEncodeTimingsSortsAndPacksLittleEndian(t *testing.T) {
	in := []time.Duration{3 * time.Millisecond, 258 * time.Microsecond, time.Millisecond}
	got := EncodeTimings(in)
	want := []byte{
		0x02, 0x01, 0x00, 0x00, // 258 µs
		0xe8, 0x03, 0x00, 0x00, // 1000 µs
		0xb8, 0x0b, 0x00, 0x00, // 3000 µs
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("EncodeTimings = % x\nwant           % x", got, want)
	}
	if in[0] != 3*time.Millisecond {
		t.Fatal("EncodeTimings reordered the caller's slice")
	}
}

func TestTimingsRoundTrip(t *testing.T) {
	in := []time.Duration{20 * time.Millisecond, 500 * time.Nanosecond, 2 * time.Hour, -time.Second}
	got, err := DecodeTimings(EncodeTimings(in))
	if err != nil {
		t.Fatal(err)
	}
	// negative clamps to 0, sub-microsecond truncates to 0, over-range clamps to the maximum
	want := []uint32{0, 0, 20000, math.MaxUint32}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestEncodeEmptyTimings(t *testing.T) {
	if b := EncodeTimings(nil); b == nil || len(b) != 0 {
		t.Fatalf("EncodeTimings(nil) = %v; want an empty, non-nil slice (the column is NOT NULL)", b)
	}
}

func TestDecodeTimingsRejectsBadLength(t *testing.T) {
	if _, err := DecodeTimings([]byte{1, 2, 3}); err == nil {
		t.Fatal("DecodeTimings accepted a blob whose length is not a multiple of 4")
	}
}
