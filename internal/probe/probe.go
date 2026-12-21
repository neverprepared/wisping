// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package probe defines what every probe has in common: the contract the
// scheduler calls, and name resolution before a round.
package probe

import (
	"context"
	"net/netip"
	"time"

	"github.com/neverprepared/wisping/internal/config"
)

// RoundSettings are the timing rules for one round.
type RoundSettings struct {
	Pings          int
	Spacing        time.Duration // gap between the starts of successive attempts
	Timeout        time.Duration // per attempt, from the moment it is sent
	ConnectTimeout time.Duration // tcp and http only
}

// SettingsFor extracts a target's round settings from its config.
func SettingsFor(t *config.Target) RoundSettings {
	s := t.Settings
	return RoundSettings{Pings: s.Pings, Spacing: s.Spacing, Timeout: s.Timeout, ConnectTimeout: s.ConnectTimeout}
}

// ResolvedTarget is a config target plus the address chosen for this round.
type ResolvedTarget struct {
	Target *config.Target
	Addr   netip.Addr
}

// Result is the outcome of one round. Timings holds one latency per
// successful attempt, in no particular order, so len(Timings) == Sent - Lost.
type Result struct {
	Sent    int
	Lost    int
	Timings []time.Duration
}

// AllLost is the result of a round in which no attempt succeeded, including
// one that could not start because the name did not resolve.
func AllLost(pings int) Result {
	return Result{Sent: pings, Lost: pings}
}

// Probe runs one round against one target. It never returns an error: an
// attempt that fails for any reason is a lost attempt.
//
// Attempts are open loop: attempt k is sent at start + k*Spacing whether or
// not earlier attempts have been answered, and each has its own deadline of
// Timeout after it was sent. Round returns once every attempt is settled.
type Probe interface {
	Round(ctx context.Context, t ResolvedTarget, s RoundSettings) Result
}
