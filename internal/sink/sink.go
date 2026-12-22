// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package sink defines the one path by which a finished round reaches
// storage. In v1 the store is the sink. In v2 an agent's sink sends rounds
// over the network and the server feeds what it receives to the same store.
package sink

import "github.com/neverprepared/wisping/internal/round"

// Sink accepts a finished round. Put does not block on storage and reports
// no error: a sink that cannot keep a round counts the loss itself.
// Implementations are safe for concurrent use.
type Sink interface {
	Put(r round.Round)
}

// Func adapts a function to a Sink.
type Func func(r round.Round)

// Put calls f.
func (f Func) Put(r round.Round) { f(r) }
