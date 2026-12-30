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
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
)

// The events of relay-1's Prepare, by kind and data.
var (
	d14Prepare     = [2]string{"prepare", `{"claims":["c1"]}`}
	d14Grant       = [2]string{"cas", `{"kind":"Grant","txn":"t1","ok":true}`}
	d14Prepared    = [2]string{"prepare-result", `{"claim":"c1","cdiID":"x"}`}
	d14Quarantined = [2]string{"block-state", `{"block":"b1","to":"Quarantined"}`}
)

// d14Log is dra-voip-node's log of events in boot-3, 300 s after the epoch.
func d14Log(events ...[2]string) string {
	var b strings.Builder
	for i, e := range events {
		fmt.Fprintf(&b, `dravoip-event {"seq":%d,"process":"p","bootID":"boot-3","realtime":300000000000,"kind":"%s","data":%s}`+"\n", i+1, e[0], e[1])
	}
	return b.String()
}

// d14Record is worker w's record, whose block b1 has set 7, with a witness
// read at 300 s.
func d14Record(rv, gen int, txn, nonce, counts string) string {
	return fmt.Sprintf(`{"metadata":{"uid":"u","resourceVersion":"%d"},"spec":{"owners":[{"nodeName":"w"}],"blocks":[{"name":"b1","kamailioSetID":7}]},`+
		`"status":{"generation":%d,"txnID":"%s","witness":{"nonce":"%s","source":"kamailio","readTime":"1970-01-01T00:05:00Z","counts":[%s]}}}`, rv, gen, txn, nonce, counts)
}

const d14Dialog = `{"setID":7,"claimUID":"c1","dialogs":1,"established":1}`

// d14Slice is a version of w's slice in which b1 has the state taint, or
// none for "".
func d14Slice(state string) string {
	taints := ""
	if state != "" {
		taints = `,"taints":[{"key":"dra.voip/state","value":"` + state + `","effect":"NoSchedule"}]`
	}
	return `{"object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1"` + taints + `}]}}}` + "\n"
}

// d14EtcdRun is a good run of an etcd variant: relay-1's call lasts from
// 100 s to 500 s, etcd goes back at 200 s and the worker at 220 s, and the
// witness read at 300 s counts the call.
func d14EtcdRun(t *testing.T, variant string) map[string]string {
	step := func(op, more string, at int64) string {
		return fmt.Sprintf(`{"name":"d14","op":"%s",%s,"started":"1970-01-01T00:%02d:%02dZ","ended":"1970-01-01T00:%02d:%02dZ"}`, op, more, at/60, at%60, (at+10)/60, (at+10)%60)
	}
	const etcd = `"snapshot":{"hash":5,"revision":9}`
	state, gen, txn, end := "running", 1, "t0", "t0"
	before, after := [][2]string{d14Prepare}, [][2]string{d14Quarantined}
	switch variant {
	case "etcd-disk":
		state, before = "shutoff", nil
	case "etcd-memory-after-base-read":
		end, after = "t1", [][2]string{d14Grant, d14Prepared, d14Quarantined}
	case "etcd-memory-after-cas":
		gen, txn, end = 2, "t1", "t1"
		before, after = append(before, d14Grant), [][2]string{d14Prepared, d14Quarantined}
	}
	copied := d14Record(10, gen, txn, "n0", "")
	return map[string]string{
		"variant": variant + "\n", "controller-node.txt": "worker-b\nlisted\n", "watch-whole": "",
		"snapshot.json":      step("snapshot", `"vm":"worker-a","state":"`+state+`"`, 50),
		"etcd-snapshot.json": step("snapshot", etcd, 60), "etcd-restore.json": step("restore", etcd, 200),
		"revert.json":  step("revert", `"vm":"worker-a","state":"running"`, 220),
		"eo-copy.json": copied, "eo-restored.json": copied, "eo-granted.json": d14Record(30, 3, "t2", "n5", ""), "eo-after.json": d14Record(1001, gen, end, "n1", d14Dialog),
		"eo-watch.json":      `{"object":` + copied + `}{"object":` + d14Record(1000, gen, end, "n1", d14Dialog) + `}`,
		"relay-1-claim.json": `{"metadata":{"uid":"c1"},"status":{"allocation":{"devices":{"results":[{"device":"b1"}]}}}}`,
		"call/run.json":      m07Run(t, 100, 500, nil), "call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c1"}}]}`,
		"blockquarantines-before.json": `{"kind":"List","items":[]}`,
		"blockquarantines-after.json":  `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"WitnessDialog"}}]}`,
		"slices-watch.json":            d14Slice("") + d14Slice("Quarantined"),
		"fault-hits.log":               etcdPoints[variant] + " pause\n",
		"node-before-snapshot.log":     d14Log(before...), "node-granted.log": d14Log(d14Prepare, d14Grant, d14Prepared),
		"node-after.log":  d14Log(slices.Concat(before, after)...),
		"boot-before.txt": "boot-2\n", "marks.tsv": "revert\t220\n",
	}
}

func TestD14Etcd(t *testing.T) {
	t.Parallel()
	const read, witness, cas, disk = "etcd-memory-after-base-read", "etcd-memory-after-witness", "etcd-memory-after-cas", "etcd-disk"
	all := []string{disk, witness, read, cas}
	none := `{"kind":"List","items":[]}`
	reason := func(r string) string {
		return `{"kind":"List","items":[{"metadata":{"name":"q1"},"spec":{"node":"w","block":"b1","reason":"` + r + `"}}]}`
	}
	uncounted := func(rv string) string {
		return `{"object":` + d14Record(10, 1, "t0", "n0", "") + `}{"object":` + strings.Replace(d14Record(1000, 1, "t0", "n1", ""), "00:05:00Z", rv, 1) + `}`
	}
	unended := strings.NewReplacer(`"delete"`, `"ping"`, `"intervalEnd"`, `"x"`).Replace(m07Run(t, 100, 500, nil))
	// want are the results of d14-precondition or d14-setup, d14-witness,
	// d14-no-new-grant and d14-fail-closed. A file edited to "-" is removed.
	for _, tc := range []struct {
		name     string
		variants []string
		edit     map[string]string
		want     string
	}{
		{"good", all, nil, "holds holds holds holds"},
		{"a mismatch", all, map[string]string{"blockquarantines-after.json": reason("WitnessMismatch")}, "holds holds holds holds"},
		{"no quarantine", all, map[string]string{"blockquarantines-after.json": none}, "holds fail holds void"},
		{"no quarantine, all logs cut", []string{witness}, map[string]string{"blockquarantines-after.json": none, "node-after.log": "x", "watch-whole": "-"}, "holds fail void void"},
		{"another block quarantined", all, map[string]string{"blockquarantines-after.json": strings.Replace(reason("WitnessDialog"), "b1", "b2", 1)}, "holds fail holds void"},
		{"quarantined for another reason", all, map[string]string{"blockquarantines-after.json": reason("LocalStateStale")}, "holds void holds holds"},
		{"quarantined before", all, map[string]string{"blockquarantines-before.json": reason("WitnessDialog")}, "holds fail holds void"},
		{"no list before", all, map[string]string{"blockquarantines-before.json": "{}"}, "holds void holds void"},
		{"null items before", all, map[string]string{"blockquarantines-before.json": `{"kind":"List","items":null}`}, "holds void holds void"},
		{"the list before missing", all, map[string]string{"blockquarantines-before.json": "-"}, "holds void holds void"},
		{"the list before cut", all, map[string]string{"blockquarantines-before.json": `{"items":[`}, "holds void holds void"},
		{"the list before missing and no quarantine", all, map[string]string{"blockquarantines-before.json": "-", "blockquarantines-after.json": none}, "holds fail holds void"},
		{"the list before cut and no quarantine", all, map[string]string{"blockquarantines-before.json": `{"items":[`, "blockquarantines-after.json": none}, "holds fail holds void"},
		{"no list before, published free again", all, map[string]string{"blockquarantines-before.json": "{}", "slices-watch.json": d14Slice("Quarantined") + d14Slice("")}, "holds void holds fail"},
		{"no list before, never published as Quarantined", all, map[string]string{"blockquarantines-before.json": "{}", "slices-watch.json": d14Slice("")}, "holds void holds void"},
		{"no list after", all, map[string]string{"blockquarantines-after.json": "{}"}, "holds void holds void"},
		{"no list after, a witness without the call", all, map[string]string{"blockquarantines-after.json": "{}", "eo-watch.json": uncounted("00:05:00Z")}, "holds fail holds void"},
		{"no witness", all, map[string]string{"eo-watch.json": `{"object":` + d14Record(10, 1, "t0", "n0", "") + `}`}, "holds void holds holds"},
		{"a witness without the call", all, map[string]string{"eo-watch.json": uncounted("00:05:00Z")}, "holds fail holds holds"},
		{"a witness after the call", all, map[string]string{"eo-watch.json": uncounted("00:09:00Z")}, "holds void holds holds"},
		{"a dialog on another set", all, map[string]string{"eo-watch.json": strings.ReplaceAll(uncounted("00:05:00Z"), `"counts":[]`, `"counts":[{"setID":8,"dialogs":1}]`)}, "holds fail holds holds"},
		{"a dialog without a set", all, map[string]string{"eo-watch.json": strings.ReplaceAll(uncounted("00:05:00Z"), `"counts":[]`, `"unattributed":1`)}, "holds void holds holds"},
		{"another record's witness", all, map[string]string{"eo-watch.json": strings.ReplaceAll(uncounted("00:05:00Z"), `"uid":"u"`, `"uid":"v"`)}, "holds void holds holds"},
		{"granted again", []string{witness}, map[string]string{"node-after.log": d14Log(d14Prepare, d14Grant, d14Prepared, d14Quarantined)}, "holds holds fail holds"},
		{"granted twice", []string{read}, map[string]string{"node-after.log": d14Log(d14Prepare, d14Grant, d14Prepared, d14Quarantined, d14Grant)}, "holds holds fail holds"},
		{"another CAS", []string{read}, map[string]string{"node-after.log": strings.Replace(d14Log(d14Prepare, d14Grant, d14Prepared, d14Quarantined), "t1", "t9", 1)}, "holds holds fail holds"},
		{"granted after the CAS", []string{cas}, map[string]string{"node-after.log": d14Log(d14Prepare, d14Grant, d14Prepared, d14Quarantined, d14Grant)}, "holds holds fail holds"},
		{"granted on the old disk", []string{disk}, map[string]string{"node-after.log": d14Log(d14Quarantined, d14Grant)}, "holds holds fail holds"},
		{"authorized", all, map[string]string{"node-after.log": d14Log(d14Prepare, d14Grant, d14Quarantined, [2]string{"authorize-result", `{"claim":"c1","result":"OK"}`})}, "holds holds fail holds"},
		{"another txnID at the end", all, map[string]string{"eo-after.json": d14Record(1001, 2, "t8", "n1", d14Dialog)}, "holds holds fail holds"},
		{"the paused Prepare sent no CAS", []string{read}, map[string]string{"node-after.log": d14Log(d14Prepare, d14Quarantined), "eo-after.json": d14Record(1001, 1, "t0", "n1", d14Dialog)}, "holds holds void holds"},
		{"its first CAS is not known", []string{read}, map[string]string{"node-granted.log": "-"}, "holds holds void holds"},
		{"the paused Prepare ended without a CAS", []string{read}, map[string]string{"node-granted.log": d14Log(d14Prepare, [2]string{"prepare-result", `{"claim":"c1","error":"late"}`}, d14Prepare, d14Grant)}, "holds holds void holds"},
		{"the log without the quarantine", all, map[string]string{"node-after.log": d14Log(d14Prepare)}, "holds holds void void"},
		{"the call's end not seen", all, map[string]string{"call/run.json": unended}, "holds holds holds holds"},
		{"the log cut", []string{witness}, map[string]string{"node-after.log": strings.TrimSuffix(d14Log(d14Prepare, d14Quarantined), "}\n")}, "holds holds void void"},
		{"granted, the log cut", []string{disk, witness}, map[string]string{"node-after.log": strings.TrimSuffix(d14Log(d14Prepare, d14Grant, d14Quarantined), "}\n")}, "holds holds fail void"},
		{"free again in the log", []string{disk, witness, cas}, map[string]string{"node-after.log": d14Log(d14Prepare, d14Quarantined, [2]string{"block-state", `{"block":"b1","to":"Available"}`})}, "holds holds holds fail"},
		{"published free again", all, map[string]string{"slices-watch.json": d14Slice("Quarantined") + d14Slice("")}, "holds holds holds fail"},
		{"never published as Quarantined", all, map[string]string{"slices-watch.json": d14Slice("")}, "holds holds holds fail"},
		{"the watch ended", all, map[string]string{"slices-watch.json": d14Slice(""), "watch-whole": "-"}, "holds holds holds void"},
		{"no pause", []string{witness, read, cas}, map[string]string{"fault-hits.log": "-"}, "void holds holds holds"},
		{"the record moved before the cut was whole", []string{disk, witness, read}, map[string]string{"eo-restored.json": d14Record(11, 1, "t0", "n0", "")}, "void holds holds holds"},
		{"the record had not moved on", all, map[string]string{"eo-granted.json": d14Record(30, 1, "t2", "n5", "")}, "void holds holds holds"},
		{"the worker back before etcd", all, map[string]string{"revert.json": `{"vm":"worker-a","name":"d14","op":"revert","state":"running","started":"1970-01-01T00:02:30Z","ended":"1970-01-01T00:02:40Z"}`}, "void holds holds holds"},
		{"another etcd snapshot", all, map[string]string{"etcd-snapshot.json": `{"name":"d14","op":"snapshot","snapshot":{"hash":6}}`}, "void holds holds holds"},
		{"another etcd snapshot and no quarantine", all, map[string]string{"etcd-snapshot.json": `{"name":"d14","op":"snapshot","snapshot":{"hash":6}}`, "blockquarantines-after.json": none}, "setup fail holds void"},
		{"another etcd snapshot and a grant", []string{witness}, map[string]string{"etcd-snapshot.json": `{"name":"d14","op":"snapshot","snapshot":{"hash":6}}`, "node-after.log": d14Log(d14Prepare, d14Grant, d14Quarantined)}, "void holds fail holds"},
		{"the call answered after the restore", all, map[string]string{"call/run.json": m07Run(t, 205, 500, nil)}, "void holds holds holds"},
		{"the call ended before the revert", all, map[string]string{"call/run.json": m07Run(t, 100, 205, nil)}, "void holds holds holds"},
		{"no call and no quarantine", all, map[string]string{"call/run.json": "-", "blockquarantines-after.json": none}, "setup fail holds void"},
		{"another relay", all, map[string]string{"call-relayepochs.json": `{"items":[{"spec":{"claimUID":"c1"}},{"spec":{"claimUID":"c2"}}]}`}, "void holds holds holds"},
		{"another relay and no quarantine", all, map[string]string{"call-relayepochs.json": none, "blockquarantines-after.json": none}, "setup fail holds void"},
	} {
		for _, v := range tc.variants {
			t.Run(tc.name+"/"+v, func(t *testing.T) {
				dir, files := t.TempDir(), map[string]string{}
				for name, s := range d14EtcdRun(t, v) {
					if e, ok := tc.edit[name]; ok {
						s = e
					}
					if s != "-" {
						files[filepath.Join(dir, name)] = s
					}
				}
				labfake.WriteFiles(t, files)
				obs, err := D14(dir)
				if err != nil || len(obs) != 5 || obs[0].Kind != "d14-placement" {
					t.Fatalf("D14() = %+v, %v; want 5 observations, the first d14-placement", obs, err)
				}
				var got []string
				for _, o := range obs[1:] {
					r := string(o.Result)
					if o.Kind == "d14-setup" && o.Result == "void" {
						r = "setup"
					}
					got = append(got, r)
				}
				if g := strings.Join(got, " "); g != tc.want {
					t.Errorf("D14() = %s, want %s: %+v", g, tc.want, obs)
				}
				for _, list := range []string{"blockquarantines-before.json", "blockquarantines-after.json"} {
					if why := fmt.Sprint(obs[4].Reasons); tc.edit[list] == "{}" && !strings.Contains(why, list) {
						t.Errorf("d14-fail-closed without %s: %s, want it named", list, why)
					}
				}
			})
		}
	}
}
