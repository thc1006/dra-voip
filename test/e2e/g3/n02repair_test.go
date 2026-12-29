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
	"crypto/sha256"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// repairRevoked is what the ingress prints of a revocation.
const repairRevoked = `{"Forward":{"First":20016,"Last":20019,"To":""},"Deleted":[],"Left":null}`

// repairKinds are the kinds of N02Repair's observations.
var repairKinds = []string{"n02-repair-steps", "n02-repair-old-flow", "n02-repair-first-call", "n02-repair-new-call"}

// ingressRTP is the port at the ingress that the calls' media goes to.
const ingressRTP = "10.77.0.9:20016"

// uaRTP are where the UAs send their media from.
var uaRTP = map[string]string{"ua-a": "10.77.0.21:4000", "ua-b": "10.77.0.22:4000", "ua-c": "10.77.0.23:4000", "ua-d": "10.77.0.24:4000"}

// repairRTP is a UA's log of n packets of 20 ms from start s on.
func repairRTP(s float64, n int, from, to string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s\t%s\t%s\t7\t%d\t%d\t0\tfalse\t%064d\n", at(s+0.02*float64(i)).Format(time.RFC3339Nano), from, to, i, 160*i, i)
	}
	return b.String()
}

// spokenBy is what ua sends in the first 15 s.
func spokenBy(t *testing.T, ua string) []int16 {
	t.Helper()
	u, err := topology.G0b().UA(ua)
	if err != nil {
		t.Fatal(err)
	}
	return playfile.Reference(playfile.Build(playfile.Spec{UA: ua, Freq: tone.Frequencies[u.Tone], Amplitude: g0a.ToneAmplitude, Seconds: 15}))
}

// repairFlow is the old flow each half second in from to to, to dst.
func repairFlow(dst string, from, to float64) (udps []capture.UDP) {
	for s := from; s < to; s += 0.5 {
		udps = append(udps, capture.UDP{At: at(s), Src: netip.MustParseAddrPort("10.77.0.21:4000"), Dst: netip.MustParseAddrPort(dst), Payload: []byte("old")})
	}
	return udps
}

// udpsBefore is what of udps came before s.
func udpsBefore(udps []capture.UDP, s float64) []capture.UDP {
	return slices.DeleteFunc(slices.Clone(udps), func(u capture.UDP) bool { return !u.At.Before(at(s)) })
}

// n02Run is a run of n02repair.sh: its files, and the old flow on the
// bridge and at worker-a.
type n02Run struct {
	files     map[string]string
	bridge, a []capture.UDP
}

// revoked puts what the ingress printed in r's file and worker-b's range.
func (r *n02Run) revoked(did string) {
	r.files["revoked.json"] = did
	r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], fmt.Sprintf("%x", sha256.Sum256([]byte(repairRevoked))),
		fmt.Sprintf("%x", sha256.Sum256([]byte(did))), 1)
}

// writeN02Repair writes the run of a good repair as edit changes it: calls
// at 1 s and 200 s, the ingress's rule changed at 103 s, the range revoked
// at 106 s and at worker-b at 120 s, and the old flow from 100 s to 123 s.
func writeN02Repair(t *testing.T, edit func(r *n02Run)) string {
	t.Helper()
	ranges := fmt.Sprintf(`{"first":20016,"last":20019,"record":"ra","retired":true},{"first":20016,"last":20019,"record":"rb","revocationRef":"%x"}`,
		sha256.Sum256([]byte(repairRevoked)))
	r := n02Run{files: map[string]string{
		"revoked.json":                 repairRevoked,
		"partitions.json":              `{"kind":"List","items":[{"spec":{"advertisedIP":"10.77.0.11","ranges":[]}},{"spec":{"advertisedIP":"10.77.0.9","ranges":[` + ranges + `]}}]}`,
		"records-end.json":             `{"kind":"List","items":[{"metadata":{"name":"ra"},"spec":{"owners":[{"nodeName":"worker-b"},{"nodeName":"worker-a"}]}},{"metadata":{"name":"rb"},"spec":{"owners":[{"nodeName":"worker-b"}]}}]}`,
		"labcap.exit":                  "0\n",
		"capture/bridge.json":          `{"Stop": {"Signaled": true, "DropsKnown": true}}`,
		"capture/tap-lm-worker-a.json": `{"Stop": {"Signaled": true, "DropsKnown": true}}`,
	}}
	for _, m := range []struct {
		name string
		s    float64
	}{{"rule-only", 103}, {"revoke", 106}, {"revoked", 106.2}, {"forwarded", 120}, {"late-end", 123}} {
		r.files["marks.tsv"] += fmt.Sprintf("%s\t%.3f\n", m.name, float64(at(m.s).UnixMilli())/1000)
	}
	calls := map[string]struct {
		s   float64
		uas [2]string
	}{"first": {1, [2]string{"ua-a", "ua-b"}}, "new": {200, [2]string{"ua-c", "ua-d"}}}
	for name, c := range calls {
		for _, ua := range c.uas {
			d := name + "/" + ua + "/out/"
			r.files[d+"rtp-out.tsv"] = repairRTP(c.s, 750, uaRTP[ua], ingressRTP)
			r.files[d+"rtp-in.tsv"] = repairRTP(c.s, 750, ingressRTP, uaRTP[ua])
			r.files[d+"exit-status"] = "0\n"
		}
	}
	r.bridge = append(repairFlow(ingressRTP, 1, 16), repairFlow(ingressRTP, 100, 123)...)
	r.a = append(repairFlow("10.77.0.11:20016", 1, 16), repairFlow("10.77.0.11:20016", 100, 106)...)
	if edit != nil {
		edit(&r)
	}
	dir := t.TempDir()
	for name, s := range r.files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range calls {
		for i, ua := range c.uas {
			if err := wav.Write(filepath.Join(dir, name, ua, "out", "recv.wav"), 8000, spokenBy(t, c.uas[1-i])); err != nil {
				t.Fatal(err)
			}
		}
	}
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "bridge.pcap"), r.bridge)
	pcaptest.WriteUDP(t, filepath.Join(dir, "capture", "tap-lm-worker-a.pcap"), r.a)
	return dir
}

// repairIs judges dir and wants an observation of each of repairKinds,
// and only those of want to not pass, each with its result and the text in
// its reasons.
func repairIs(t *testing.T, dir string, want map[string][2]string) {
	t.Helper()
	obs, err := N02Repair(dir)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range obs {
		kinds = append(kinds, o.Kind)
		w, ok := want[o.Kind]
		if !ok {
			w = [2]string{"holds", ""}
		}
		if got := fmt.Sprint(o.Reasons); string(o.Result) != w[0] || !strings.Contains(got, w[1]) {
			t.Errorf("%s = %s %s, want %s with %q", o.Kind, o.Result, got, w[0], w[1])
		}
	}
	if !slices.Equal(kinds, repairKinds) {
		t.Errorf("observations of %q, want %q", kinds, repairKinds)
	}
}

func TestN02Repair(t *testing.T) {
	const steps, flow, first, second = "n02-repair-steps", "n02-repair-old-flow", "n02-repair-first-call", "n02-repair-new-call"
	cut := func(files map[string]string, name string) { files[name] = files[name][:len(files[name])-9] }
	// viaWorkerB puts worker-b's address in place of the ingress's in a middle line of log name.
	viaWorkerB := func(r *n02Run, name string) {
		l := strings.SplitAfter(r.files[name], "\n")
		l[400] = strings.Replace(l[400], ingressRTP, "10.77.0.12:20016", 1)
		r.files[name] = strings.Join(l, "")
	}
	late := repairFlow("10.77.0.11:20016", 110, 111)
	for name, tc := range map[string]struct {
		edit func(r *n02Run)
		want map[string][2]string
	}{
		"good": {nil, nil},
		"a step did not succeed": {func(r *n02Run) { r.files["stopped-at"] = "retire\n" },
			map[string][2]string{steps: {"fail", "stopped at retire"}}},
		"a step did not succeed, and no records": {func(r *n02Run) {
			r.files["stopped-at"] = "retire\n"
			delete(r.files, "partitions.json")
		}, map[string][2]string{steps: {"fail", "stopped at retire"}}},
		"stopped-at is empty": {func(r *n02Run) { r.files["stopped-at"] = "" }, map[string][2]string{steps: {"void", "stopped-at"}}},
		"worker-a's range is in effect": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `,"retired":true`, "", 1)
			delete(r.files, "revoked.json")
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b has another range": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"first":20016,"last":20019,"record":"rb"`, `"first":20020,"last":20023,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b's range is retired": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"record":"rb"`, `"record":"rb","retired":true`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b's range starts later": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"first":20016,"last":20019,"record":"rb"`, `"first":20018,"last":20019,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"no partition":       {func(r *n02Run) { r.files["partitions.json"] = `{"kind":"List","items":[]}` }, map[string][2]string{steps: {"fail", "no AddressPartition"}}},
		"another revocation": {func(r *n02Run) { r.files["revoked.json"] = repairRevoked + "\n" }, map[string][2]string{steps: {"fail", "revocationRef"}}},
		"no revocationRef, and no revoked.json": {func(r *n02Run) {
			p, _, _ := strings.Cut(r.files["partitions.json"], `,"revocationRef"`)
			r.files["partitions.json"] = p + "}]}}]}"
			delete(r.files, "revoked.json")
		}, map[string][2]string{steps: {"fail", "no revocationRef"}}},
		"worker-b's range ends earlier": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"last":20019,"record":"rb"`, `"last":20018,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-a has two ranges": {func(r *n02Run) {
			r.files["partitions.json"] = strings.TrimSuffix(r.files["partitions.json"], "]}}]}") + `,{"first":20024,"last":20027,"record":"ra"}]}}]}`
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b has two ranges": {func(r *n02Run) {
			r.files["partitions.json"] = strings.TrimSuffix(r.files["partitions.json"], "]}}]}") + `,{"first":20024,"last":20027,"record":"rb"}]}}]}`
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"the ingress still forwards": {func(r *n02Run) {
			r.revoked(strings.Replace(repairRevoked, `"To":""`, `"To":"10.77.0.11"`, 1))
		}, map[string][2]string{steps: {"void", "not the range"}}},
		"the ingress revoked another range": {func(r *n02Run) { r.revoked(strings.Replace(repairRevoked, "20019", "20018", 1)) },
			map[string][2]string{steps: {"void", "not the range"}}},
		"a flow is left": {func(r *n02Run) { r.revoked(strings.Replace(repairRevoked, "null", "[{}]", 1)) },
			map[string][2]string{steps: {"void", "no flow left"}}},
		"partitions are a Status": {func(r *n02Run) { r.files["partitions.json"] = `{"kind":"Status"}` }, map[string][2]string{steps: {"void", "partitions.json"}}},
		"records are {}":          {func(r *n02Run) { r.files["records-end.json"] = `{}` }, map[string][2]string{steps: {"void", "records-end.json"}}},
		"no revoked.json":         {func(r *n02Run) { delete(r.files, "revoked.json") }, map[string][2]string{steps: {"void", "revoked.json"}}},
		"revoked.json is cut":     {func(r *n02Run) { cut(r.files, "revoked.json") }, map[string][2]string{steps: {"void", "revoked.json"}}},
		"partitions are cut":      {func(r *n02Run) { cut(r.files, "partitions.json") }, map[string][2]string{steps: {"void", "partitions.json"}}},
		"records are empty":       {func(r *n02Run) { r.files["records-end.json"] = "" }, map[string][2]string{steps: {"void", "records-end.json"}}},
		"worker-a got the old flow": {func(r *n02Run) { r.a = append(r.a, late...) },
			map[string][2]string{flow: {"fail", "2 packets of the old flow after the revocation"}}},
		"worker-a got the old flow, and the sender's capture is gone": {func(r *n02Run) {
			r.a = append(r.a, late...)
			delete(r.files, "capture/bridge.json")
		}, map[string][2]string{flow: {"fail", "bridge"}}},
		"worker-a got the old flow, and its capture lost packets": {func(r *n02Run) {
			r.a = append(r.a, late...)
			r.files["capture/tap-lm-worker-a.json"] = `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 3}}`
		}, map[string][2]string{flow: {"fail", "kernel drops 3"}}},
		"worker-a's capture lost packets": {func(r *n02Run) {
			r.files["capture/tap-lm-worker-a.json"] = `{"Stop": {"Signaled": true, "DropsKnown": true, "KernelDrops": 3}}`
		}, map[string][2]string{flow: {"void", "kernel drops 3"}}},
		"another flow to worker-a": {func(r *n02Run) {
			late := repairFlow("10.77.0.11:20018", 110, 111.5)
			late[0].Src, late[1].Src = netip.MustParseAddrPort("10.77.0.23:4000"), netip.MustParseAddrPort("10.77.0.21:4001")
			late[0].Dst, late[1].Dst = netip.MustParseAddrPort("10.77.0.11:20016"), netip.MustParseAddrPort("10.77.0.11:20016")
			r.a = append(r.a, late...)
		}, nil},
		"the rule alone stopped the old flow": {func(r *n02Run) { r.a = udpsBefore(r.a, 103) }, map[string][2]string{flow: {"void", "only the ingress's rule"}}},
		"the old flow ended early":            {func(r *n02Run) { r.bridge = udpsBefore(r.bridge, 115) }, map[string][2]string{flow: {"void", "was not sent"}}},
		"the old flow was not sent under the revocation": {func(r *n02Run) {
			r.bridge = append(udpsBefore(r.bridge, 106), repairFlow(ingressRTP, 121, 123)...)
		}, map[string][2]string{flow: {"void", "was not sent"}}},
		"the old flow paused": {func(r *n02Run) {
			r.files["marks.tsv"] = strings.Replace(r.files["marks.tsv"], fmt.Sprint(at(120).Unix()), fmt.Sprint(at(135).Unix()), 1)
			r.bridge = append(udpsBefore(r.bridge, 103.5), repairFlow(ingressRTP, 133.5, 138)...)
		}, map[string][2]string{flow: {"void", "paused for 30.5s"}}},
		"the range was dropped for long": {func(r *n02Run) {
			r.files["marks.tsv"] = strings.Replace(r.files["marks.tsv"], fmt.Sprint(at(120).Unix()), fmt.Sprint(at(136).Unix()), 1)
			r.bridge = append(r.bridge, repairFlow(ingressRTP, 123, 139)...)
		}, map[string][2]string{flow: {"void", "dropped for 30s"}}},
		"worker-a got the old flow after a long drop": {func(r *n02Run) {
			r.files["marks.tsv"] = strings.Replace(r.files["marks.tsv"], fmt.Sprint(at(120).Unix()), fmt.Sprint(at(136).Unix()), 1)
			r.bridge = append(r.bridge, repairFlow(ingressRTP, 123, 139)...)
			r.a = append(r.a, late...)
		}, map[string][2]string{flow: {"fail", "dropped for 30s"}}},
		"no mark of the revocation": {func(r *n02Run) {
			r.files["marks.tsv"] = strings.Replace(r.files["marks.tsv"], "revoked\t", "other\t", 1)
		}, map[string][2]string{flow: {"void", "no revoked"}}},
		"marks are cut":  {func(r *n02Run) { cut(r.files, "marks.tsv") }, map[string][2]string{flow: {"void", "marks.tsv"}}},
		"no labcap.exit": {func(r *n02Run) { delete(r.files, "labcap.exit") }, map[string][2]string{flow: {"void", "labcap's exit"}}},
		"worker-a got the old flow, and the marks are cut": {func(r *n02Run) {
			r.a = append(r.a, late...)
			cut(r.files, "marks.tsv")
		}, map[string][2]string{flow: {"fail", "marks.tsv"}}},
		"ua-a's log is gone": {func(r *n02Run) { delete(r.files, "first/ua-a/out/rtp-out.tsv") },
			map[string][2]string{flow: {"void", "rtp-out.tsv"}, first: {"void", "ua-a to ua-b"}}},
		"ua-d heard nothing, and ua-c's log is cut": {func(r *n02Run) {
			r.files["new/ua-d/out/rtp-in.tsv"] = ""
			cut(r.files, "new/ua-c/out/rtp-in.tsv")
		}, map[string][2]string{second: {"fail", "ua-d to ua-c: "}}},
		"ua-d heard worker-b itself, and its peer has no log": {func(r *n02Run) {
			r.files["new/ua-d/out/rtp-in.tsv"] = repairRTP(200, 750, "10.77.0.12:20016", uaRTP["ua-d"])
			delete(r.files, "new/ua-c/out/rtp-out.tsv")
		}, map[string][2]string{second: {"fail", "ua-c to ua-d: media came from 10.77.0.12:20016"}}},
		"ua-c's media paused near the start": {func(r *n02Run) {
			l := strings.SplitAfter(r.files["new/ua-d/out/rtp-in.tsv"], "\n")
			r.files["new/ua-d/out/rtp-in.tsv"] = strings.Join(append(l[:80:80], l[110:]...), "")
		}, map[string][2]string{second: {"fail", "ua-c to ua-d: no packet for"}}},
		"ua-d's logs lack lines": {func(r *n02Run) {
			l := strings.SplitAfter(r.files["new/ua-d/out/rtp-in.tsv"], "\n")
			r.files["new/ua-d/out/rtp-in.tsv"] = strings.Join(append(l[:300:300], l[330:]...), "")
			r.files["new/ua-d/out/exit-status"] = "3\n"
		}, map[string][2]string{second: {"void", "may lack lines"}}},
		"ua-c's script failed": {func(r *n02Run) { r.files["new/ua-c/out/exit-status"] = "1\n" }, map[string][2]string{second: {"void", "ua-c's part of the call"}}},
		"ua-c's script failed, and ua-d heard nothing": {func(r *n02Run) {
			r.files["new/ua-c/out/exit-status"], r.files["new/ua-d/out/rtp-in.tsv"] = "1\n", ""
		}, map[string][2]string{second: {"fail", "ua-c to ua-d: no packet for"}}},
		"ua-c's media paused": {func(r *n02Run) {
			l := strings.SplitAfter(r.files["new/ua-d/out/rtp-in.tsv"], "\n")
			r.files["new/ua-d/out/rtp-in.tsv"] = strings.Join(append(l[:300:300], l[330:]...), "")
		}, map[string][2]string{second: {"fail", "ua-c to ua-d: no packet for"}}},
		"ua-d sent for a short time": {func(r *n02Run) { r.files["new/ua-d/out/rtp-out.tsv"] = repairRTP(200, 400, uaRTP["ua-d"], ingressRTP) },
			map[string][2]string{second: {"fail", "ua-d to ua-c: 400 packets"}}},
		"ua-c sent past the ingress, and its peer has no log": {func(r *n02Run) {
			r.files["new/ua-c/out/rtp-out.tsv"] = repairRTP(200, 750, uaRTP["ua-c"], "10.77.0.12:20016")
			delete(r.files, "new/ua-d/out/rtp-in.tsv")
		}, map[string][2]string{second: {"fail", "not to the ingress"}}},
		"one packet to ua-d came from worker-b itself": {func(r *n02Run) { viaWorkerB(r, "new/ua-d/out/rtp-in.tsv") },
			map[string][2]string{second: {"fail", "ua-c to ua-d: media came from 10.77.0.12:20016"}}},
		"one packet of ua-c went to worker-b itself": {func(r *n02Run) { viaWorkerB(r, "new/ua-c/out/rtp-out.tsv") },
			map[string][2]string{second: {"fail", "ua-c to ua-d: media went to 10.77.0.12:20016"}}},
		"ua-d did not end": {func(r *n02Run) { delete(r.files, "new/ua-d/out/exit-status") }, map[string][2]string{second: {"void", "exit-status"}}},
	} {
		t.Run(name, func(t *testing.T) { repairIs(t, writeN02Repair(t, tc.edit), tc.want) })
	}
}

// The recordings and captures are not whole, or have another UA's tone.
func TestN02RepairRecordings(t *testing.T) {
	const flow, second = "n02-repair-old-flow", "n02-repair-new-call"
	truncate := func(name string, keep int64) func(dir string) error {
		return func(dir string) error {
			st, err := os.Stat(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			if keep < 0 {
				keep += st.Size()
			}
			return os.Truncate(filepath.Join(dir, name), keep)
		}
	}
	const recv = "new/ua-d/out/recv.wav"
	for name, tc := range map[string]struct {
		edit func(dir string) error
		want map[string][2]string
	}{
		"no recording":    {func(dir string) error { return os.Remove(filepath.Join(dir, recv)) }, map[string][2]string{second: {"void", "recv.wav"}}},
		"empty recording": {truncate(recv, 0), map[string][2]string{second: {"void", "recv.wav"}}},
		"ua-a's tone": {func(dir string) error { return wav.Write(filepath.Join(dir, recv), 8000, spokenBy(t, "ua-a")) },
			map[string][2]string{second: {"fail", "ua-c to ua-d: content/pass"}}},
		"silence": {func(dir string) error { return wav.Write(filepath.Join(dir, recv), 8000, make([]int16, 120000)) },
			map[string][2]string{second: {"fail", "ua-c to ua-d: acceptance-limit/p-percent"}}},
		"worker-a's capture is empty":  {truncate("capture/tap-lm-worker-a.pcap", 0), map[string][2]string{flow: {"void", "tap-lm-worker-a"}}},
		"worker-a's capture is cut":    {truncate("capture/tap-lm-worker-a.pcap", -5), map[string][2]string{flow: {"void", "tap-lm-worker-a"}}},
		"the bridge's capture is gone": {func(dir string) error { return os.Remove(filepath.Join(dir, "capture/bridge.pcap")) }, map[string][2]string{flow: {"void", "bridge.pcap"}}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := writeN02Repair(t, nil)
			if err := tc.edit(dir); err != nil {
				t.Fatal(err)
			}
			repairIs(t, dir, tc.want)
		})
	}
}
