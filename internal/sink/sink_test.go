// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package sink_test

import (
	"testing"

	"github.com/neverprepared/wisping/internal/round"
	"github.com/neverprepared/wisping/internal/sink"
	"github.com/neverprepared/wisping/internal/store"
)

// The store is the v1 sink; this fails to compile if it stops being one.
var _ sink.Sink = (*store.Store)(nil)

func TestFuncPassesTheRoundThrough(t *testing.T) {
	var got []round.Round
	var s sink.Sink = sink.Func(func(r round.Round) { got = append(got, r) })
	s.Put(round.Round{Target: "a", Source: "local", Time: 7, Sent: 1, Lost: 1})
	if len(got) != 1 || got[0].Target != "a" || got[0].Time != 7 {
		t.Fatalf("got %+v", got)
	}
}
