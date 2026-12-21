// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package config

import (
	"testing"
	"time"
)

func TestParseDuration(t *testing.T) {
	good := map[string]time.Duration{
		"900ms": 900 * time.Millisecond,
		"60s":   time.Minute,
		"5m":    5 * time.Minute,
		"2h":    2 * time.Hour,
		"30d":   30 * 24 * time.Hour,
		"1y":    365 * 24 * time.Hour,
		"5y":    5 * 365 * 24 * time.Hour,
	}
	for in, want := range good {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("ParseDuration(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "60", "s", "1.5s", "-5s", "5 s", "1w", "99999999999y"} {
		if _, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) succeeded, want an error", in)
		}
	}
}
