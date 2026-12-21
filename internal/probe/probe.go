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

	// Unmeasured means the round did not measure the network: the probe
	// could not send at all, or the round was cut short. Sent and Lost are
	// still filled in, but the caller must not store the round; it leaves a
	// gap instead of recording loss that did not happen on the network.
	Unmeasured bool
}

// AllLost is the result of a round in which no attempt succeeded. It is
// real, measured loss, and that includes a round that could not start
// because the name did not resolve, which is deliberately recorded as loss.
// Compare Unmeasured.
func AllLost(pings int) Result {
	return Result{Sent: pings, Lost: pings}
}

// Unmeasured is the result of a round the probe could not measure because of
// a local inability, such as having no socket. Unlike AllLost it says
// nothing about the target, and the caller does not store it.
func Unmeasured(pings int) Result {
	return Result{Sent: pings, Lost: pings, Unmeasured: true}
}

// Probe runs one round against one target. It never returns an error: an
// attempt that fails for any reason is a lost attempt. A round that could
// not be measured at all (the probe cannot send, or ctx ended before every
// attempt was settled) is reported with Unmeasured set, and the caller
// discards it.
//
// Attempts are open loop: attempt k is sent at start + k*Spacing whether or
// not earlier attempts have been answered, and each has its own deadline of
// Timeout after it was sent. Round returns once every attempt is settled.
type Probe interface {
	Round(ctx context.Context, t ResolvedTarget, s RoundSettings) Result
}
