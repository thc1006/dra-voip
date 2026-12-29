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

package g3

import (
	"fmt"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
)

// labMedia is a packet of relay-a's to a UA's port at second s.
func labMedia(to string, s float64) capture.UDP {
	return capture.UDP{At: at(s), Src: netip.MustParseAddrPort("10.77.0.11:30000"), Dst: netip.MustParseAddrPort(to), Payload: make([]byte, 12)}
}

// writeF01Lab writes a run of f01lab.sh whose relay-a was killed at 20 s
// and returns its capture.
func writeF01Lab(t *testing.T, dir string) []capture.UDP {
	t.Helper()
	files := map[string]string{
		"held.json":           "{}",
		"labcap.exit":         "0\n",
		"capture/bridge.json": `{"Stop": {"ExitCode": 0, "Signaled": true, "DropsKnown": true, "KernelDrops": 0}}`,
		"marks.tsv":           "kill\t1020.0\nkilled\t1020.1\nhangup\t1080.0\n",
		"kill.json":           fmt.Sprintf(`{"alive": true, "at": %d}`, at(20.05).UnixNano()),
		"procs-before.txt":    "10 5 voip-relay\n11 6 rtpengine\n",
		"topology.json":       `{"Relays": [{"Name": "relay-1", "IP": "10.77.0.11", "MediaMin": 30000, "MediaMax": 30063}, {"Name": "relay-2", "IP": "10.77.0.12", "MediaMin": 30000, "MediaMax": 30063}]}`,
	}
	var udps []capture.UDP
	for i, call := range f01Held {
		files[call+"/ua-a/out/steps.jsonl"] = fmt.Sprintf(`{"id": "call", "callID": "c%d", "result": "SIP/2.0 200 OK"}`+"\n"+`{"id": "bye", "start": %q, "result": "SIP/2.0 200 OK"}`+"\n",
			i+1, at(80).Format(time.RFC3339Nano))
		for j, ua := range []string{"ua-a", "ua-b"} {
			to := fmt.Sprintf("10.77.0.%d:%d", 21+j, 4000+2*i)
			files[call+"/"+ua+"/out/rtp-in.tsv"] = packets(at(11), 3, to, "a")
			udps = append(udps, labMedia(to, 11), labMedia(to, 19.9))
		}
	}
	for f, s := range files {
		writeFile(t, filepath.Join(dir, f), s)
	}
	return udps
}

func TestF01LabJudge(t *testing.T) {
	const good = "f01-precondition holds, f01-kill holds, f01-one-rtpengine holds, f01-media-stopped holds"
	with := func(kind, result string) string {
		i := strings.Index(good, kind)
		_, rest, _ := strings.Cut(good[i+len(kind)+1:], ",")
		if rest != "" {
			rest = "," + rest
		}
		return good[:i] + kind + " " + result + rest
	}
	file := func(name, s string) func(*testing.T, string) {
		return func(t *testing.T, dir string) { writeFile(t, filepath.Join(dir, name), s) }
	}
	late := labMedia("10.77.0.21:4000", 20.7)
	for _, tc := range []struct {
		name string
		edit func(t *testing.T, dir string)
		more []capture.UDP
		want string
	}{
		{name: "as F01 expects", want: good},
		{name: "relay-a goes on", more: []capture.UDP{late}, want: with("f01-media-stopped", "fail")},
		{name: "labcap failed", edit: file("labcap.exit", "1\n"), want: with("f01-media-stopped", "void")},
		{name: "relay-a goes on, and packets dropped", edit: file("capture/bridge.json", `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 3}}`), more: []capture.UDP{late},
			want: with("f01-media-stopped", "fail")},
		{name: "relay-a goes on with no RTPengine killed", edit: file("kill.json", `{"alive": false, "at": 1020050000000}`), more: []capture.UDP{late},
			want: strings.Replace(with("f01-media-stopped", "fail"), "f01-precondition holds", "f01-precondition void", 1)},
		{name: "media only from the kill on", edit: file("marks.tsv", "kill\t1010.0\nkilled\t1010.1\nhangup\t1080.0\n"),
			want: strings.Replace(with("f01-media-stopped", "fail"), "f01-kill holds", "f01-kill void", 1)},
		{name: "two RTPengines", edit: file("procs-before.txt", "11 6 rtpengine\n12 7 rtpengine\n"), want: with("f01-one-rtpengine", "fail")},
		{name: "no RTPengine listed", edit: file("procs-before.txt", "10 5 voip-relay\n"), want: with("f01-one-rtpengine", "void")},
		{name: "a call without media", edit: file(f01Held[1]+"/ua-b/out/rtp-in.tsv", ""), want: with("f01-kill", "void")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			udps := append(writeF01Lab(t, dir), tc.more...)
			pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), udps)
			if tc.edit != nil {
				tc.edit(t, dir)
			}
			obs, err := F01(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got := labKinds(obs); got != tc.want {
				t.Errorf("F01() = %s, want %s\n%+v", got, tc.want, obs)
			}
		})
	}
}

// labKinds lists each observation's kind and result.
func labKinds(obs []g1.Observation) string {
	var s []string
	for _, o := range obs {
		s = append(s, o.Kind+" "+string(o.Result))
	}
	return strings.Join(s, ", ")
}
