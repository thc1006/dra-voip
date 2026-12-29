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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
)

func TestM19MixedRelays(t *testing.T) {
	const old, cur = "localhost/dra-voip/rtpengine@sha256:e0", "localhost/dra-voip/rtpengine-26.3@sha256:e3"
	pod := func(uid, image, id string, restarts int) string {
		return fmt.Sprintf(`{"metadata": {"uid": %q}, "spec": {"containers": [{"name": "relay", "image": %q}]},
			"status": {"containerStatuses": [{"name": "relay", "containerID": %q, "restartCount": %d}]}}`, uid, image, id, restarts)
	}
	images := func(first string, at1 int, second string, at2 int, third string, at3 int) string {
		return fmt.Sprintf("relay-2\t%s\t%d\nrelay-1\t%s\t%d\nrelay-3\t%s\t%d\n", first, at1, second, at2, third, at3)
	}
	acts := func(at1, at2, at3 int) string {
		return fmt.Sprintf("reinvite-1\t%d\nreinvite-2\t%d\nbye\t%d\n", at1, at2, at3)
	}
	good := map[string]string{
		"images.tsv":              images(cur, 1000, old, 1030, cur, 1070),
		"marks.tsv":               acts(1045, 1080, 1090),
		"pods/relay-1-ready.json": pod("p1", old, "c1", 0), "pods/relay-1-end.json": pod("p1", old, "c1", 0),
		"pods/relay-2-ready.json": pod("p2", cur, "c2", 0), "pods/relay-2-end.json": pod("p2", cur, "c2", 0),
		"pods/relay-3-ready.json": pod("p3", cur, "c3", 0), "pods/relay-3-end.json": pod("p3", cur, "c3", 0),
	}
	for _, tc := range []struct {
		name, file, s string
		want          string // m19-relays and m19-precondition
		why           string // of either
	}{
		{"as the driver runs it", "", "", "holds holds", ""},
		{"relay-1 with 26.3", "pods/relay-1-ready.json", pod("p1", cur, "c1", 0), "fail holds", `relay-1 has the image "` + cur},
		{"relay-3 with 26.0", "pods/relay-3-ready.json", pod("p3", old, "c3", 0), "fail holds", `relay-3 has the image "` + old},
		{"relay-2 replaced", "pods/relay-2-end.json", pod("p4", cur, "c2", 0), "fail holds", "relay-2 was {pod:p2"},
		{"relay-2 restarted", "pods/relay-2-end.json", pod("p2", cur, "c4", 1), "fail holds", "restarts:1"},
		{"relay-2 changed image", "pods/relay-2-end.json", pod("p2", old, "c2", 0), "fail holds", "relay-2 was {pod:p2"},
		{"no Pod at the end", "pods/relay-1-end.json", "", "void holds", "relay-1-end.json"},
		{"no Pod once Ready", "pods/relay-3-ready.json", "", "void holds", "relay-3-ready.json"},
		{"an empty Pod", "pods/relay-1-ready.json", "{}", "void holds", "relay-1-ready.json has no Pod"},
		{"no images", "images.tsv", "", "void void", "images.tsv"},
		{"images cut", "images.tsv", strings.TrimSuffix(good["images.tsv"], "0\n"), "void void", "images.tsv: bad line"},
		{"a line of images cut", "images.tsv", good["images.tsv"] + "relay-3\t", "void void", "images.tsv: bad line"},
		{"no image of relay-3", "images.tsv", strings.Join(strings.SplitAfter(good["images.tsv"], "\n")[:2], ""), "void void", "images.tsv has no image for relay-3"},
		{"no change", "images.tsv", images(cur, 1000, cur, 1030, cur, 1070), "fail void", "before relay-1, want rtpengine"},
		{"26.0 after the first re-INVITE", "images.tsv", images(cur, 1000, old, 1050, cur, 1070), "holds void", "trigger of ua-c's first re-INVITE at"},
		{"26.3 after the BYE", "images.tsv", images(cur, 1000, old, 1030, cur, 1095), "holds void", "trigger of ua-c's BYE at"},
		{"both re-INVITEs before 26.3", "marks.tsv", acts(1045, 1050, 1090), "holds void", "second re-INVITE at"},
		{"first re-INVITE after 26.3", "marks.tsv", acts(1075, 1080, 1090), "holds void", "RTPengine 26.3 for relay-3 at"},
		{"no second re-INVITE", "marks.tsv", "reinvite-1\t1045\nbye\t1090\n", "holds void", "no trigger of ua-c's second re-INVITE"},
		{"no BYE", "marks.tsv", "reinvite-1\t1045\nreinvite-2\t1080\n", "holds void", "no trigger of ua-c's BYE"},
		{"no marks", "marks.tsv", "", "holds void", "marks.tsv"},
	} {
		dir := t.TempDir()
		for file, s := range good {
			if file == tc.file {
				s = tc.s
			}
			if s != "" {
				writeFile(t, filepath.Join(dir, file), s)
			}
		}
		obs, err := m19Mixed(dir)
		if err != nil {
			t.Fatal(err)
		}
		last := obs[len(obs)-2:]
		if got := string(last[0].Result) + " " + string(last[1].Result); got != tc.want || !strings.Contains(fmt.Sprint([]g1.Observation(last)), tc.why) {
			t.Errorf("%s: m19-relays and m19-precondition are %s, want %s for %q: %q", tc.name, got, tc.want, tc.why, last)
		}
	}
	// What goes wrong in ua-c's call fails the run, as the driver did its part,
	// and hides no other fail.
	const call = "9 send INVITE sip:ua-d@10.77.0.24 SIP/2.0 (1 INVITE)\n10 recv SIP/2.0 200 OK (1 INVITE)\n10 send ACK sip:ua-d@10.77.0.24 SIP/2.0 (1 ACK)\n"
	for name, log := range map[string]string{
		"a BYE from ua-d before the first re-INVITE": call + "20 recv BYE sip:ua-c@10.77.0.23:5060 SIP/2.0 (1 BYE)\n",
		"500 to the first re-INVITE":                 call + "44 send INVITE sip:ua-d@10.77.0.24 SIP/2.0 (2 INVITE)\n45 recv SIP/2.0 500 Server Internal Error (2 INVITE)\n",
		"503 to the INVITE":                          "9 send INVITE sip:ua-d@10.77.0.24 SIP/2.0 (1 INVITE)\n10 recv SIP/2.0 503 Service Unavailable (1 INVITE)\n",
	} {
		dir := t.TempDir()
		for file, s := range good {
			writeFile(t, filepath.Join(dir, file), s)
		}
		var lines strings.Builder
		for l := range strings.Lines(log) {
			sec, rest, _ := strings.Cut(l, " ")
			n, err := strconv.ParseFloat(sec, 64)
			if err != nil {
				t.Fatal(err)
			}
			lines.WriteString(at(n).Format(time.RFC3339Nano) + " " + rest)
		}
		writeFile(t, filepath.Join(dir, "held/ua-c/out/sip.log"), lines.String())
		writeFile(t, filepath.Join(dir, "pods/relay-2-end.json"), pod("p2", cur, "c4", 1))
		obs, err := m19Mixed(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := g1.VariantRun{Observations: obs}
		r.Judge()
		why := fmt.Sprint(r.Verdict.Reasons)
		if r.Verdict.Value != "FAIL" || !strings.Contains(why, "/m19-held-sip: ") || !strings.Contains(why, "/m19-relays: ") {
			t.Errorf("%s, relay-2 restarted: verdict %+v, want FAIL for m19-held-sip and m19-relays", name, *r.Verdict)
		}
	}
	// A violation stays a fail beside a file that was not read.
	dir := t.TempDir()
	for file, s := range good {
		writeFile(t, filepath.Join(dir, file), s)
	}
	writeFile(t, filepath.Join(dir, "pods/relay-1-ready.json"), "")
	writeFile(t, filepath.Join(dir, "pods/relay-2-end.json"), pod("p2", cur, "c4", 1))
	obs, err := m19Mixed(dir)
	if err != nil || obs[len(obs)-2].Result != "fail" {
		t.Errorf("relay-2 restarted, relay-1's Pod empty: %q, %v; want m19-relays to fail", obs[len(obs)-2:], err)
	}
}
