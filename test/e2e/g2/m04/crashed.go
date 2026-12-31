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

package m04

import (
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// uaCrashed says which UA of the call in dir, whose run.json is call, ended by
// itself, or returns "": its pjsua's exit status is not 0, and a whole bridge
// capture has nothing of it from a time on while its peer went on. Until then
// the relay left no gap toward either UA, and all that failed is the tone or
// the length of a recording.
func uaCrashed(dir string, call runjson.Run) string {
	for _, j := range call.Judgments {
		if j.Result == "fail" && j.Kind != runjson.JudgmentKind(judge.Pass) && j.Kind != runjson.JudgmentKind(judge.RecordingLength) {
			return ""
		}
	}
	stderr, _ := os.ReadFile(filepath.Join(dir, "capture", "tcpdump.stderr"))
	bridge, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil || sip.BridgeLost(st, string(stderr)) != "" {
		return ""
	}
	c, t := callOf(dir), topology.G0b()
	log, _ := os.ReadFile(filepath.Join(dir, c.Caller, "out", "pjsua.log"))
	sides, _ := g2.ReadSides(bytes.NewReader(log), bytes.NewReader(nil))
	a, aerr := t.UA(c.Caller)
	b, berr := t.UA(c.Callee)
	if sides.CallID == "" || aerr != nil || berr != nil {
		return ""
	}
	e := sip.Establish(bridge, sides.CallID, netip.AddrPortFrom(a.IP, t.SIPPort), netip.AddrPortFrom(t.Kamailio.IP, t.SIPPort))
	for _, p := range [][2]topology.UA{{a, b}, {b, a}} {
		ua, peer := p[0], p[1]
		exit, err := os.ReadFile(filepath.Join(dir, ua.Name, "out", "exit-status"))
		status := string(bytes.TrimSpace(exit))
		if err != nil || status == "" || status == "0" {
			continue
		}
		var last time.Time
		for _, u := range bridge {
			if u.Src.Addr() == ua.IP {
				last = u.At
			}
		}
		up := e.Relay[netip.AddrPortFrom(ua.IP, t.SIPPort)]
		down := e.Relay[netip.AddrPortFrom(peer.IP, t.SIPPort)]
		sent, heard := mediaTo(bridge, up), mediaTo(bridge, down)
		if len(sent) == 0 || len(heard) == 0 || !heard[len(heard)-1].At.After(last.Add(sip.MaxGap)) {
			continue
		}
		from := slices.MaxFunc([]time.Time{sent[0].At, heard[0].At}, time.Time.Compare).Add(time.Second)
		toPeer := sip.Way{Sender: ua.Name, Up: up, Down: netip.AddrPortFrom(peer.IP, peer.RTPPort), Bridge: bridge}
		toUA := sip.Way{Sender: peer.Name, Up: down, Down: netip.AddrPortFrom(ua.IP, ua.RTPPort), Bridge: bridge}
		if !gapless(toPeer, from, last) || !gapless(toUA, from, last) {
			continue
		}
		return fmt.Sprintf("%s's pjsua exited with %s and sent nothing after %s, while %s went on", ua.Name, status, clock(last), peer.Name)
	}
	return ""
}

// mediaTo returns the RTP packets in udps to dst.
func mediaTo(udps []capture.UDP, dst netip.AddrPort) []capture.UDP {
	return slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool {
		_, _, err := rtp.Parse(u.Payload)
		return err != nil || u.Dst != dst
	})
}

// gapless reports whether the relay left no gap in w from from to to.
func gapless(w sip.Way, from, to time.Time) bool {
	fails, voids := w.Gaps(nil, from, from, to)
	return from.Before(to) && len(fails) == 0 && len(voids) == 0
}
