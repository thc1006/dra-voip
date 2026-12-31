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

package x04

import (
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

const epochC = "fedcba9876543210fedcba9876543210"

// ngOf is an NG message of command cmd, and of call unless it is empty.
func ngOf(cookie, cmd, call string) string {
	v := fmt.Sprintf("7:command%d:%s", len(cmd), cmd)
	if call != "" {
		v = fmt.Sprintf("7:call-id%d:%s", len(call), call) + v
	}
	return cookie + " d" + v + "e"
}

// backendConn is a connection from a gate's port to RTPengine's: its SYN,
// then a segment for each of msgs, all captured twice as on any.
func backendConn(from, to uint16, msgs ...string) []capture.TCP {
	lo := netip.MustParseAddr("127.0.0.1")
	seg := capture.TCP{At: time.Unix(1, 0), Src: netip.AddrPortFrom(lo, from), Dst: netip.AddrPortFrom(lo, to), Seq: 100, SYN: true}
	out := []capture.TCP{seg, seg}
	seg.SYN, seg.ACK, seg.Seq = false, true, 101
	for _, m := range msgs {
		seg.Payload = []byte(m)
		out = append(out, seg, seg)
		seg.Seq += uint32(len(m))
	}
	return out
}

func TestJudgeM12Backend(t *testing.T) {
	t.Parallel()
	a := backendConn(40000, 26400, ngOf("ping", "ping", ""), ngOf(epochA+"-1", "offer", "call-a"), ngOf(epochA+"-2", "delete", "call-a"))
	offer, del := ngOf(epochC+"-1", "offer", "call-c"), ngOf(epochC+"-9", "delete", "call-c")
	c := func(msgs ...string) []capture.TCP {
		return append(slices.Clone(a), backendConn(40002, 26400, slices.Concat([]string{ngOf("ping", "ping", ""), offer}, msgs)...)...)
	}
	clean := c(ngOf(epochC+"-2", "answer", "call-c"), ngOf(epochC+"-3", "query", "call-c"), ngOf(epochC+"-4", "list", ""), del)
	// The second of its messages is missing.
	holed := slices.Delete(backendConn(40008, 26400, offer, offer, ngOf(epochC+"-3", "list", "")), 4, 6)
	late, latePing := backendConn(40006, 26400, ngOf(epochA+"-3", "offer", "call-a")), backendConn(40006, 26400, ngOf(epochA+"-3", "ping", ""))
	// Its last message comes a second after the others'.
	stays := backendConn(40000, 26400, ngOf(epochA+"-1", "offer", "call-a"), ngOf(epochA+"-3", "offer", "call-a"))
	stays[4].At, stays[5].At = time.Unix(2, 0), time.Unix(2, 0)
	record := filepath.Join("capture", "relay-worker-a.json")
	pcap := filepath.Join("capture", "relay-worker-a.pcap")
	for _, tc := range []struct {
		name, want, reason string
		segs               []capture.TCP
		files              map[string]string // in place of the run's; removed when empty
	}{
		{"c's commands, a ping and a list", "holds", "", clean, nil},
		{"another block's backend", "holds", "", append(backendConn(40004, 26401, ngOf(epochC+"-7", "offer", "call-b")), clean...), nil},
		{"a's offer sent on", "fail", `"offer" of call call-a under cookie ` + epochC + "-2", c(ngOf(epochC+"-2", "offer", "call-a"), del), nil},
		{"a's offer sent on, labcap failed", "fail", `"offer" of call call-a`, c(ngOf(epochC+"-2", "offer", "call-a"), del), map[string]string{"labcap.exit": "1\n"}},
		{"a's offer sent on, cut inside a record", "fail", "cut inside a record", c(ngOf(epochC+"-2", "offer", "call-a"), del), map[string]string{pcap: "cut"}},
		{"a's offer sent on, another connection with a hole", "fail", "the capture missed bytes", append(c(ngOf(epochC+"-2", "offer", "call-a"), del), holed...), nil},
		{"a's offer sent on, and bytes of no message", "fail", "of no NG message", c(ngOf(epochC+"-2", "offer", "call-a"), del, "x"), nil},
		{"a's offer sent on after a hole", "fail", `"offer" of call call-a`, append(slices.Clone(clean), slices.Delete(backendConn(40008, 26400, offer, offer, ngOf(epochC+"-2", "offer", "call-a")), 4, 6)...), nil},
		{"a's gate sends after the handover", "fail", `"offer" of call call-a under cookie ` + epochA, append(slices.Clone(clean), late...), nil},
		{"a's gate sends call c's delete", "fail", `"delete" of call call-c under cookie ` + epochA, append(slices.Clone(clean), backendConn(40006, 26400, ngOf(epochA+"-3", "delete", "call-c"))...), nil},
		{"a's gate sends on its old connection after the handover", "fail", `"offer" of call call-a under cookie ` + epochA, append(stays, clean[len(a):]...), nil},
		{"a's gate pings after the handover", "fail", `"ping" of call <nil> under cookie ` + epochA, append(slices.Clone(clean), latePing...), nil},
		{"a's offer sent on after bytes of no message", "fail", `"offer" of call call-a`, c("xx", ngOf(epochC+"-2", "offer", "call-a"), del), nil},
		{"a's offer under Kamailio's own cookie", "fail", `"offer" of call call-a under cookie 5_1`, c(ngOf("5_1", "offer", "call-a"), del), nil},
		{"c's query under Kamailio's own cookie", "void", `the cookie "5_1", which no gate gives`, c(ngOf("5_1", "query", "call-c"), del), nil},
		{"c's query under Kamailio's own cookie before a's gate sent its last", "void", "which no gate gives",
			slices.Concat(backendConn(40010, 26400, ngOf("5_1", "query", "call-c")), clean), nil},
		{"a query of call a", "fail", `"query" of call call-a`, c(ngOf(epochC+"-2", "query", "call-a"), del), nil},
		{"on another connection", "fail", `"delete" of call call-a`, append(slices.Clone(clean), backendConn(40006, 26400, ngOf(epochC+"-1", "delete", "call-a"))...), nil},
		{"a command of no call", "fail", `"statistics" of call <nil>`, c(ngOf(epochC+"-2", "statistics", ""), del), nil},
		{"no delete of c", "void", "no delete of call call-c", c(), nil},
		{"no offer of c", "void", "no offer of call call-c", append(slices.Clone(a), backendConn(40002, 26400, del)...), nil},
		{"bytes of no message", "void", "of no NG message", c(del, "x"), nil},
		{"the capture began on an open connection", "void", "of no NG message", append(slices.Clone(a), backendConn(40002, 26400, offer[:9], offer[9:], del)[4:]...), nil},
		{"a segment missed", "void", "the capture missed bytes", append(slices.Clone(a), slices.Delete(backendConn(40002, 26400, offer, del, del), 4, 6)...), nil},
		{"labcap failed", "void", "labcap's exit status", clean, map[string]string{"labcap.exit": "1\n"}},
		{"kernel drops", "void", "kernel drops 2", clean, map[string]string{record: strings.Replace(wholeStop, `"KernelDrops": 0`, `"KernelDrops": 2`, 1)}},
		{"no record", "void", "capture's record", clean, map[string]string{record: ""}},
		{"no capture", "void", "is not judged", clean, map[string]string{pcap: ""}},
		{"cut inside a record", "void", "cut inside a record", clean, map[string]string{pcap: "cut"}},
		{"no such block", "void", "no EndpointOwnership has block", clean, map[string]string{"endpointownerships.json": `{"items": []}`}},
		{"no inventory", "void", "is not judged", clean, map[string]string{"endpointownerships.json": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeRun(t, nil, callC)
			files := map[string]string{"labcap.exit": "0\n", record: wholeStop,
				"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b-1", "relayBackend": {"port": 26400}}, {"name": "b-2", "relayBackend": {"port": 26401}}]}}]}`}
			maps.Copy(files, tc.files)
			cut, replaced := files[pcap]
			delete(files, pcap)
			maps.DeleteFunc(files, func(_, content string) bool { return content == "" })
			for name, content := range files {
				labfake.WriteFiles(t, map[string]string{filepath.Join(dir, name): content})
			}
			if !replaced || cut != "" {
				writeTCP(t, filepath.Join(dir, pcap), tc.segs, cut != "")
			}
			obs, err := JudgeM12(dir)
			if err != nil || len(obs) != 9 || obs[5].Kind != "m12-backend-clean" || string(obs[5].Result) != tc.want ||
				!strings.Contains(fmt.Sprint(obs[5].Reasons), tc.reason) {
				t.Errorf("JudgeM12() = %+v, %v; want m12-backend-clean %s with %q", obs, err, tc.want, tc.reason)
			}
		})
	}
}

// writeTCP writes segs to file, whose last record it cuts short with cut.
func writeTCP(t *testing.T, file string, segs []capture.TCP, cut bool) {
	t.Helper()
	labfake.WriteFiles(t, map[string]string{file: ""})
	pcaptest.WriteTCP(t, file, segs)
	if !cut {
		return
	}
	fi, err := os.Stat(file)
	if err == nil {
		err = os.Truncate(file, fi.Size()-1)
	}
	if err != nil {
		t.Fatal(err)
	}
}
