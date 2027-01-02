//go:build g0a && rtpengine263 && linux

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

package kamailiocfg_test

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// With WITH_DTLS and the flags of strict, the SRTP of two pjsuas goes on both
// ways, and the relay keeps as many media sockets, after a 488 to the caller's
// hold and after a later re-INVITE that succeeds, with WITH_ROLLBACK and
// without. The test logs the DTLS datagrams and does not judge them.
func TestG2RollbackDTLS(t *testing.T) {
	for name, define := range map[string]string{"rollback": "#!define WITH_ROLLBACK\n", "restore": ""} {
		t.Run(name, func(t *testing.T) {
			r := startRTPengine(t, g0a.RTPengine263Image)
			gate := startGate(t, r, "claim-1")
			k := startCfg(t, strict(append([]byte(define), dtlsCfg...)), uaList,
				fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (1, 'udp:%s');\n", gate.LocalAddr()))
			k.open(map[int]string{1: "1:1:claim-1:" + gateEpoch})
			call := map[string]*between{"ua-a": newBetween(t, k.sip, r.Relay), "ua-b": newBetween(t, k.sip, r.Relay)}
			k.startPjsua("ua-b", call)
			k.startPjsua("ua-a", call)

			// flowing waits for n more RTP packets each way of both pjsuas.
			flowing := func(n int, when string) {
				t.Helper()
				since := time.Now()
				for name, b := range call {
					if !eventuallyWithin(10*time.Second+time.Duration(n)*20*time.Millisecond, func() bool {
						from, to := b.pcmu(since)
						return len(from) >= n && len(to) >= n
					}) {
						from, to := b.pcmu(since)
						t.Fatalf("%s: %d RTP packets from %s and %d to it in %v, want %d", when, len(from), name, len(to), time.Since(since), n)
					}
				}
			}
			// reinvite has the caller's pjsua send the re-INVITE of menu key
			// and returns when its final response came.
			reinvite := func(key, status string) time.Time {
				t.Helper()
				sent := time.Now()
				if err := k.rt.Exec(t.Context(), k.name+"-ua-a", "sh", "-c", `echo "$1" > /run/pjsua/stdin`, "sh", key); err != nil {
					t.Fatal(err)
				}
				var final sipResponse
				if !eventually(func() bool { _, final = call["ua-a"].recorded(); return final.at.After(sent) }) || !strings.HasPrefix(final.start, "SIP/2.0 "+status) {
					t.Fatalf("re-INVITE: final response %q, want %s", final.start, status)
				}
				return final.at
			}
			const negotiated = "DTLS-SRTP successfully negotiated"

			flowing(50, "after the setup")
			sockets, handshakes := r.sockets(t), strings.Count(r.settledLog(t), negotiated)
			hold := time.Now()
			call["ua-b"].reject.Store(true)
			rejected := reinvite("H", "488")
			// The offers are the setup's, the re-INVITE's and the restore's.
			if b, o, a := r.commands(t, "rollback"), r.commands(t, "offer"), r.commands(t, "answer"); b != 0 || o != 3 || a != 2 {
				t.Errorf("RTPengine got %d rollbacks, %d offers and %d answers, want 0, 3 and 2", b, o, a)
			}
			// RTPengine sends its ClientHello again 1, 3, 7 and 15 s after the first.
			flowing(1000, "after the 488")
			if n := r.sockets(t); n != sockets {
				t.Errorf("%d media sockets of the relay after the 488, want the %d of the setup", n, sockets)
			}
			call["ua-b"].reject.Store(false)
			accepted := reinvite("v", "200")
			flowing(250, "after the 200 to the later re-INVITE")
			if n := r.sockets(t); n != sockets {
				t.Errorf("%d media sockets of the relay after the 200, want the %d of the setup", n, sockets)
			}
			t.Logf("488 %v after the hold, 200 %v after the 488; %d media sockets; %d DTLS handshakes in RTPengine's log after the setup, %d at the end",
				rejected.Sub(hold).Round(time.Millisecond), accepted.Sub(rejected).Round(time.Millisecond), sockets, handshakes, strings.Count(r.settledLog(t), negotiated))
			for name, b := range call {
				k.checkMedia(name, b, hold, rejected)
			}
		})
	}
}

// startPjsua starts pjsua name, ua-a or ua-b, of the call from ua-a to ua-b,
// with DTLS-SRTP and behind its between.
func (k *g2) startPjsua(name string, call map[string]*between) {
	k.t.Helper()
	top := topology.Topology{SIPPort: 5060, Network: k.name, Kamailio: topology.Host{Name: "kamailio", IP: call[name].in}}
	for i, ua := range []string{"ua-a", "ua-b"} {
		ip := call[ua].out
		if ua == name {
			ip = call[ua].ua
		}
		top.UAs = append(top.UAs, topology.UA{Host: topology.Host{Name: ua, IP: ip}, RTPPort: 4000, Tone: i})
	}
	argsOf := g0a.CallerArgs
	if name == "ua-b" {
		argsOf = g0a.CalleeArgs
	}
	args, err := argsOf(top, g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 5 * time.Minute})
	if err != nil {
		k.t.Fatal(err)
	}
	dir := k.t.TempDir()
	for _, d := range []string{"in", "out"} {
		if err := os.MkdirAll(filepath.Join(dir, name, d), 0o755); err != nil {
			k.t.Fatal(err)
		}
	}
	if err := wav.Write(filepath.Join(dir, name, "in", "tone.wav"), 8000, tone.Sine(1000, g0a.ToneAmplitude, 0, 8000, 8000)); err != nil {
		k.t.Fatal(err)
	}
	s := g0a.UASpec(top, dir, map[string]string{"io.dravoip.tool": "g2cfg-test"}, topology.UA{Host: topology.Host{Name: name}}, append(slices.Clone(g0a.DTLSArgs), args...))
	s.Image, s.Network, s.HostNetwork, s.KeepID, s.AsCaller = g0a.PjsuaDTLSImage, "", true, false, true
	k.t.Cleanup(func() { containertest.Remove(k.t, k.rt, s.Name) })
	if err := k.rt.Start(k.t.Context(), s); err != nil {
		k.t.Fatal(err)
	}
	if err := g0a.WaitUA(k.t.Context(), k.rt, s.Name, time.Minute); err != nil {
		k.t.Fatal(err)
	}
}

// pcmu returns when RTP of payload type 0 came from the UA and went to it
// since at. Its header is in the clear in SRTP too.
func (b *between) pcmu(at time.Time) (from, to []time.Time) {
	media, _ := b.recorded()
	for _, u := range media {
		switch {
		case u.At.Before(at) || len(u.Payload) < 12 || u.Payload[0]>>6 != 2 || u.Payload[1]&0x7f != 0:
		case u.Src.Addr() == b.ua:
			from = append(from, u.At)
		default:
			to = append(to, u.At)
		}
	}
	return from, to
}

var loggedKey = regexp.MustCompile(`([TR])X: AES_CM_128_HMAC_SHA1_80 key=(\S+)`)

// checkMedia checks that all RTP and RTCP of pjsua name is SRTP under the keys
// in its log and that the RTP has no gap of a second since hold. It logs the
// first record of each DTLS datagram, with its time after the hold's 488.
func (k *g2) checkMedia(name string, b *between, hold, rejected time.Time) {
	k.t.Helper()
	log, err := k.rt.ExecOutput(k.t.Context(), k.name+"-"+name, "cat", "/run/pjsua/pjsua.log")
	if err != nil {
		k.t.Fatal(err)
	}
	masters := map[string][]byte{}
	for _, m := range loggedKey.FindAllSubmatch(log, -1) {
		master, err := base64.StdEncoding.DecodeString(string(m[2]))
		if err != nil {
			k.t.Fatalf("a key in the log of %s is not base64", name)
		}
		masters[string(m[1])] = append(masters[string(m[1])], master...)
	}
	// Open would take RTP from an address without a key as it is.
	if masters["T"] == nil || masters["R"] == nil {
		k.t.Fatalf("%s logged no SRTP keys", name)
	}
	media, _ := b.recorded()
	keys := srtp.Keys{}
	var packets []capture.UDP
	for _, u := range media {
		// RFC 7983: a first byte of 20 to 63 is DTLS.
		if p := u.Payload; len(p) > 13 && p[0] >= 20 && p[0] <= 63 {
			epoch, kind := binary.BigEndian.Uint16(p[3:]), ""
			if p[0] == 22 && epoch == 0 {
				kind = fmt.Sprintf(", handshake type %d", p[13])
			}
			k.t.Logf("%s: %v after the 488, %v to %v: DTLS content type %d, epoch %d%s", name, u.At.Sub(rejected).Round(time.Millisecond), u.Src, u.Dst, p[0], epoch, kind)
			continue
		}
		packets = append(packets, u)
		keys[u.Src] = masters["R"]
		if u.Src.Addr() == b.ua {
			keys[u.Src] = masters["T"]
		}
	}
	opened, dropped, err := srtp.Open(packets, keys)
	if err != nil || len(opened) != len(packets) {
		k.t.Errorf("%s: %d of %d RTP and RTCP packets are under its keys, %d not, %v", name, len(opened), len(packets), len(dropped), err)
	}
	from, to := b.pcmu(hold)
	for way, at := range map[string][]time.Time{"from": from, "to": to} {
		var gap time.Duration
		for i := range at[1:] {
			gap = max(gap, at[i+1].Sub(at[i]))
		}
		k.t.Logf("%s: %d RTP packets %s it since the hold, longest gap %v; %d keys logged", name, len(at), way, gap.Round(time.Millisecond), (len(masters["T"])+len(masters["R"]))/srtp.KeyLen)
		if gap >= time.Second {
			k.t.Errorf("no RTP %s %s for %v", way, name, gap)
		}
	}
}
