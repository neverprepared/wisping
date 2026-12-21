// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

package icmp

import (
	"testing"

	xicmp "golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// asReply turns an echo request built by buildEcho into the reply a host
// would send: same body, reply type.
func asReply(t *testing.T, v6 bool, request []byte) []byte {
	t.Helper()
	proto := protoICMPv4
	if v6 {
		proto = protoICMPv6
	}
	msg, err := xicmp.ParseMessage(proto, request)
	if err != nil {
		t.Fatal(err)
	}
	msg.Type = ipv4.ICMPTypeEchoReply
	if v6 {
		msg.Type = ipv6.ICMPTypeEchoReply
	}
	out, err := msg.Marshal(nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestEchoRoundTrip(t *testing.T) {
	for _, v6 := range []bool{false, true} {
		req, err := buildEcho(v6, 0x1234, 65535, 0xdeadbeefcafef00d, 42)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(req) - 8; got != payloadLen {
			t.Errorf("v6=%v: payload is %d bytes, want %d", v6, got, payloadLen)
		}
		got, ok := parseReply(v6, asReply(t, v6, req))
		want := reply{id: 0x1234, seq: 65535, token: 0xdeadbeefcafef00d, counter: 42}
		if !ok || got != want {
			t.Errorf("v6=%v: parseReply = %+v, %v; want %+v, true", v6, got, ok, want)
		}
	}
}

func TestParseReplyRejectsEverythingElse(t *testing.T) {
	req4, _ := buildEcho(false, 1, 1, 1, 1)
	req6, _ := buildEcho(true, 1, 1, 1, 1)
	short, _ := (&xicmp.Message{Type: ipv4.ICMPTypeEchoReply, Body: &xicmp.Echo{ID: 1, Seq: 1, Data: []byte("short")}}).Marshal(nil)
	unreachable, _ := (&xicmp.Message{Type: ipv4.ICMPTypeDestinationUnreachable, Body: &xicmp.DstUnreach{Data: make([]byte, 28)}}).Marshal(nil)

	cases := map[string]struct {
		v6 bool
		b  []byte
	}{
		"an IPv4 echo request":            {false, req4},
		"an IPv6 echo request":            {true, req6},
		"a reply with a foreign payload":  {false, short},
		"a destination-unreachable error": {false, unreachable},
		"an IPv4 reply read as IPv6":      {true, asReply(t, false, req4)},
		"truncated bytes":                 {false, []byte{0, 0, 0}},
		"nothing":                         {false, nil},
	}
	for name, c := range cases {
		if _, ok := parseReply(c.v6, c.b); ok {
			t.Errorf("parseReply accepted %s", name)
		}
	}
}
