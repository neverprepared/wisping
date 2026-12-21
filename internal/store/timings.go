// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package store

import (
	"encoding/binary"
	"errors"
	"math"
	"slices"
	"time"
)

// EncodeTimings packs latencies for the raw.timings column: sorted ascending,
// each as a little-endian unsigned 32-bit count of microseconds. Values are
// clamped to the representable range. The result is never nil.
func EncodeTimings(timings []time.Duration) []byte {
	us := make([]uint32, len(timings))
	for i, d := range timings {
		switch m := d.Microseconds(); {
		case m < 0:
			us[i] = 0
		case m > math.MaxUint32:
			us[i] = math.MaxUint32
		default:
			us[i] = uint32(m)
		}
	}
	slices.Sort(us)
	out := make([]byte, 0, 4*len(us))
	for _, v := range us {
		out = binary.LittleEndian.AppendUint32(out, v)
	}
	return out
}

// DecodeTimings unpacks a raw.timings blob into microseconds.
func DecodeTimings(b []byte) ([]uint32, error) {
	if len(b)%4 != 0 {
		return nil, errors.New("store: timings blob length is not a multiple of 4")
	}
	out := make([]uint32, len(b)/4)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return out, nil
}
