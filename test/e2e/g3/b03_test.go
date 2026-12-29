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
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ourRelay is where the UAs of b02Run's call send their media.
const ourRelay = "10.77.0.12:20600"

// b03Run is the files of a run in mode, whose changes each began at 1 s
// beside a call from 0 s to 8 s.
func b03Run(mode string) map[string]string {
	ng := `UNCONN 0 0 0.0.0.0:2223 0.0.0.0:* users:(("rtpengine",pid=9,fd=5))` + "\n"
	sockets := "# node worker-b\n" + `UNCONN 0 0 10.77.0.12:20600 0.0.0.0:* users:(("rtpengine",pid=7,fd=9))` + "\n"
	files := map[string]string{"plan.json": `{"mode": "` + mode + `"}`, "install.txt": "g2 seed=7 relays kubevoip\n",
		"ours/sockets/worker-b-added.txt": sockets + "# pod relay-rtpengine-2-x\n" + ng}
	relay := "10.77.0.240:22000"
	if mode == "hostnetwork" {
		relay = "10.78.0.11:22000"
		files["install.txt"] = "g2 seed=7 relays kubevoip=hostnetwork\n"
		files["ours/sockets/worker-b-added.txt"] = sockets + ng + "# pod relay-rtpengine-1-x\n"
		files["scheduling.json"] = `{"items": [{"message": "2 node(s) didn't have free ports"}]}`
	}
	for f, s := range b02Run() {
		if strings.HasPrefix(f, "call/") {
			files["ours/"+f], files["kubevoip/"+f] = s, strings.ReplaceAll(s, ourRelay, relay)
		}
	}
	for _, d := range []string{"ours/", "kubevoip/"} {
		files[d+"changes.tsv"] = at(1).Format(time.RFC3339Nano) + "\tasked for\n" + at(5).Format(time.RFC3339Nano) + "\tremoved\n"
	}
	return files
}

// A gap in our call fails the run, one in KubeVoIP's is among the reasons,
// and missing evidence voids what needs it.
func TestB03(t *testing.T) {
	t.Parallel()
	silent := func(d string) func(map[string]string) {
		return func(f map[string]string) {
			l := strings.SplitAfter(f[d+"/call/ua-b/out/rtp-in.tsv"], "\n")
			f[d+"/call/ua-b/out/rtp-in.tsv"] = strings.Join(append(l[:100:100], l[120:]...), "")
		}
	}
	set := func(name, s string) func(map[string]string) { return func(f map[string]string) { f[name] = s } }
	drop := func(name string) func(map[string]string) {
		return func(f map[string]string) { maps.DeleteFunc(f, func(n, _ string) bool { return n == name }) }
	}
	// stopped is a run whose driver stopped in the change beside the call.
	stopped := func(d string) func(map[string]string) {
		return func(f map[string]string) {
			f[d+"/changes.tsv"] = at(1).Format(time.RFC3339Nano) + "\tasked for\n"
			delete(f, d+"/call/until")
			f[d+"/call/ua-a/out/exit-status"], f[d+"/call/ua-b/out/exit-status"] = "1\n", "1\n"
		}
	}
	// sentTo is a run whose call through KubeVoIP had a packet of ua go to addr.
	sentTo := func(ua, addr string) func(map[string]string) {
		return func(f map[string]string) {
			l := strings.SplitAfter(f["kubevoip/call/"+ua+"/out/rtp-out.tsv"], "\n")
			p := strings.Split(l[200], "\t")
			p[2] = addr
			l[200] = strings.Join(p, "\t")
			f["kubevoip/call/"+ua+"/out/rtp-out.tsv"] = strings.Join(l, "")
		}
	}
	const second = "b03-second-relay holds"
	for _, tc := range []struct {
		name, mode string
		edit       func(map[string]string)
		want       string // each row that has reasons, and its result
		err        bool
	}{
		{"service", "service", func(map[string]string) {}, "", false},
		{"host network", "hostnetwork", func(map[string]string) {}, second, false},
		{"a gap in our call", "service", silent("ours"), "b03-ours-kept fail", false},
		{"a gap in KubeVoIP's call", "service", silent("kubevoip"), "b03-kubevoip-kept holds", false},
		{"a change that did not end", "service", set("ours/changes.tsv", at(1).Format(time.RFC3339Nano)+"\tasked for\n"), "b03-ours-kept void", false},
		{"a gap in our call, a change that did not end", "service", func(f map[string]string) { silent("ours")(f); stopped("ours")(f) }, "b03-ours-kept fail", false},
		{"a gap in KubeVoIP's call, a change that did not end", "service", func(f map[string]string) { silent("kubevoip")(f); stopped("kubevoip")(f) }, "b03-kubevoip-kept void", false},
		{"a gap in KubeVoIP's call, and a stop of ua-a", "service", func(f map[string]string) { stopUA("kubevoip/call", 200, 220)(f); silent("kubevoip")(f) },
			"b03-kubevoip-kept holds", false},
		{"KubeVoIP's call from UA to UA", "service", sentTo("ua-a", "10.77.0.22:4000"), "b03-kubevoip-kept void", false},
		{"KubeVoIP's call through our relay", "service", sentTo("ua-b", ourRelay), "b03-kubevoip-kept void", false},
		{"KubeVoIP's call below its ports", "service", sentTo("ua-b", "10.77.0.240:21998"), "b03-kubevoip-kept void", false},
		{"KubeVoIP's call on the host, from UA to UA", "hostnetwork", sentTo("ua-b", "10.77.0.21:4000"), "b03-kubevoip-kept void " + second, false},
		{"KubeVoIP's call to another address, at its ports", "service", sentTo("ua-a", "10.77.0.22:22000"), "b03-kubevoip-kept void", false},
		{"KubeVoIP's call on the host, to worker-b", "hostnetwork", sentTo("ua-a", "10.78.0.12:22000"), "b03-kubevoip-kept void " + second, false},
		{"KubeVoIP's call sent nothing", "service", set("kubevoip/call/ua-a/out/rtp-out.tsv", ""), "b03-kubevoip-kept void", false},
		{"no changes", "service", drop("ours/changes.tsv"), "b03-ours-kept void", false},
		{"no time of the change", "service", set("ours/changes.tsv", "x\tremoved\n"), "b03-ours-kept void", false},
		{"no sockets", "service", drop("ours/sockets/worker-b-added.txt"), "b03-sockets void", false},
		{"KubeVoIP on the host only", "service", set("ours/sockets/worker-b-added.txt", b03Run("hostnetwork")["ours/sockets/worker-b-added.txt"]), "b03-sockets void", false},
		{"KubeVoIP not on the host", "hostnetwork", set("ours/sockets/worker-b-added.txt", b03Run("service")["ours/sockets/worker-b-added.txt"]), "b03-sockets void " + second, false},
		{"no scheduling events", "hostnetwork", set("scheduling.json", `{"items": []}`), "b03-second-relay void", false},
		{"no scheduling.json", "hostnetwork", drop("scheduling.json"), "b03-second-relay void", false},
		{"the other install", "service", set("install.txt", "g2 kubevoip=hostnetwork\n"), "", true},
		{"the other plan", "service", set("plan.json", `{"mode": "hostnetwork"}`), "", true},
		{"no such mode", "x", set("install.txt", "g2 kubevoip\n"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, files := filepath.Join(t.TempDir(), tc.mode), b03Run(tc.mode)
			tc.edit(files)
			for f, s := range files {
				writeFile(t, filepath.Join(dir, f), s)
			}
			obs, err := B03(dir)
			var got []string
			for _, o := range obs {
				if len(o.Reasons) > 0 {
					got = append(got, o.Kind+" "+string(o.Result))
				}
				s := fmt.Sprint(o.Reasons)
				if len(o.Reasons) > 0 && strings.HasPrefix(tc.name, "a gap") && !strings.Contains(s, "arrived for") ||
					o.Result == "fail" && strings.HasSuffix(tc.name, "did not end") && !strings.Contains(s, "the change beside the call did not end") {
					t.Errorf("%s does not say what was seen and what is missing: %q", o.Kind, s)
				}
			}
			if strings.Join(got, " ") != tc.want || (err != nil) != tc.err {
				t.Errorf("B03 = %+v, %v; want reasons only for %q, an error %v", obs, err, tc.want, tc.err)
			}
		})
	}
}
