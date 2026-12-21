// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package round defines the one value that travels from probing to storage.
package round

import "time"

// Round is the result of probing one target once: Sent attempts, of which
// Lost got no valid answer. Timings holds one latency per successful attempt,
// so len(Timings) == Sent - Lost.
type Round struct {
	Target  string // config path, e.g. "europe/dns"
	Source  string // where it was measured from; "local" in v1
	Time    int64  // the scheduled slot, Unix seconds UTC
	Sent    int
	Lost    int
	Timings []time.Duration
}
