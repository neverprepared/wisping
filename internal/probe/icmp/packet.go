// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 The Wisping Authors

// Package icmp is the ICMP echo probe.
package icmp

import (
	"encoding/binary"

	xicmp "golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// payloadLen is the size of the echo payload: an 8-byte process token, an
// 8-byte attempt counter, and zero padding.
const payloadLen = 56

// IANA protocol numbers, as ParseMessage wants them.
const (
	protoICMPv4 = 1
	protoICMPv6 = 58
)

// buildEcho returns an echo request ready to send.
func buildEcho(v6 bool, id int, seq uint16, token, counter uint64) ([]byte, error) {
	payload := make([]byte, payloadLen)
	binary.BigEndian.PutUint64(payload[0:8], token)
	binary.BigEndian.PutUint64(payload[8:16], counter)

	msg := xicmp.Message{
		Type: ipv4.ICMPTypeEcho,
		Body: &xicmp.Echo{ID: id, Seq: int(seq), Data: payload},
	}
	if v6 {
		msg.Type = ipv6.ICMPTypeEchoRequest
	}
	// A nil pseudo-header leaves the ICMPv6 checksum to the kernel, which
	// fills it in for both datagram and raw ICMPv6 sockets.
	return msg.Marshal(nil)
}

// reply is what parseReply extracts from an echo reply.
type reply struct {
	id      int
	seq     uint16
	token   uint64
	counter uint64
}

// parseReply decodes b and reports whether it is an echo reply carrying one
// of our payloads. Everything else that reaches an ICMP socket (echo
// requests, errors, neighbour discovery, other programs' pings with short
// payloads) yields false.
func parseReply(v6 bool, b []byte) (reply, bool) {
	proto, want := protoICMPv4, xicmp.Type(ipv4.ICMPTypeEchoReply)
	if v6 {
		proto, want = protoICMPv6, ipv6.ICMPTypeEchoReply
	}
	msg, err := xicmp.ParseMessage(proto, b)
	if err != nil || msg.Type != want {
		return reply{}, false
	}
	echo, ok := msg.Body.(*xicmp.Echo)
	if !ok || len(echo.Data) < 16 {
		return reply{}, false
	}
	return reply{
		id:      echo.ID,
		seq:     uint16(echo.Seq),
		token:   binary.BigEndian.Uint64(echo.Data[0:8]),
		counter: binary.BigEndian.Uint64(echo.Data[8:16]),
	}, true
}
