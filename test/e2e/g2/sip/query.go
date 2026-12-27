/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package sip

import (
	"fmt"
	"net/netip"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// A Query is a relay's reply to a query of call CallID, sent to its gate
// at Relay at At.
type Query struct {
	Relay, CallID string
	Reply         []byte
	At            time.Time
}

// queried returns reply, the relay's reply to a query of a call, as the
// oracle reads it, and why it does not hold the call's tags ft and tt,
// each with the relay's RTP address for its UA in l, and every media
// both sending and receiving.
func queried(reply []byte, ft, tt string, l judge.Legs) (judge.Query, []string) {
	q, err := offline.ParseQuery(reply)
	if err != nil {
		return q, []string{"the query's reply: " + err.Error()}
	}
	var fails []string
	for _, m := range q.Medias {
		if !slices.Contains(m.Flags, "send") || !slices.Contains(m.Flags, "recv") {
			fails = append(fails, fmt.Sprintf("a media has flags %q, want send and recv", m.Flags))
		}
	}
	v, _, _ := offline.DecodeBencode(reply, 0)
	d, _ := v.(map[string]any)
	tags, _ := d["tags"].(map[string]any)
	for _, t := range []struct {
		tag   string
		relay netip.AddrPort
	}{{ft, l.RelayForCaller.RTP}, {tt, l.RelayForCallee.RTP}} {
		tag, _ := tags[t.tag].(map[string]any)
		medias, _ := tag["medias"].([]any)
		var got []netip.AddrPort
		for _, m := range medias {
			md, _ := m.(map[string]any)
			streams, _ := md["streams"].([]any)
			for _, s := range streams {
				sd, _ := s.(map[string]any)
				ip, _ := sd["local address"].(string)
				port, _ := sd["local port"].(int64)
				addr, _ := netip.ParseAddr(ip)
				got = append(got, netip.AddrPortFrom(addr, uint16(port)))
			}
		}
		if !slices.Contains(got, t.relay) {
			fails = append(fails, fmt.Sprintf("tag %s has the relay's addresses %v, want %s", t.tag, got, t.relay))
		}
	}
	return q, fails
}
