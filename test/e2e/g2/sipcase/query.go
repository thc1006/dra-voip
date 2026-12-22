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

package main

import (
	"bytes"
	"fmt"
	"net/netip"
	"slices"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// offered returns the from-tag of an offer of call that the capture at
// pcap shows sent to relay with the gate's keys claim and epoch, and
// answered ok by relay.
func offered(pcap string, relay netip.AddrPort, claim, epoch, call string) (string, error) {
	udps, _, err := capture.ReadUDP(pcap)
	if err != nil {
		return "", err
	}
	for _, u := range udps {
		cookie, offer := ngDict(u.Payload)
		if u.Dst != relay || offer["command"] != "offer" || offer["call-id"] != call ||
			offer["dra-claim-uid"] != claim || offer["dra-relay-epoch"] != epoch {
			continue
		}
		if slices.ContainsFunc(udps, func(r capture.UDP) bool {
			c, reply := ngDict(r.Payload)
			return r.Src == relay && r.Dst == u.Src && c == cookie && reply["result"] == "ok"
		}) {
			tag, _ := offer["from-tag"].(string)
			return tag, nil
		}
	}
	return "", fmt.Errorf("no offer of call %s to %v under Claim UID %s and epoch %s was answered ok", call, relay, claim, epoch)
}

// ngDict returns the cookie and dictionary of the NG message b, the
// dictionary nil when b has none.
func ngDict(b []byte) (string, map[string]any) {
	cookie, rest, _ := bytes.Cut(b, []byte(" "))
	v, _, _ := offline.DecodeBencode(rest, 0) // nil on an error
	d, _ := v.(map[string]any)
	return string(cookie), d
}
