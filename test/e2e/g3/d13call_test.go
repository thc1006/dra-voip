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
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d13CallFiles are the files of a good run of d13call.sh but its call's.
func d13CallFiles() map[string]string {
	return map[string]string{
		"fence.json":            `{"stopped": "2026-12-27T10:00:00Z"}`,
		"transfer.txt":          "transferred demo.10.77.0.11 to worker-a\n",
		"worker-c.json":         `[{"name": "worker-c", "uuid": "4C6F0001-0000-4000-8000-00000000000C"}]`,
		"record-before.json":    `{"spec": {"blocks": [{"name": "b0"}], "owners": [{"machineUUID": "4c6f0001-0000-4000-8000-00000000000a"}]}}`,
		"blockquarantines.json": `{"kind": "List", "items": [{"spec": {"node": "worker-a", "block": "b0", "reason": "TransferInit"}}]}`,
		"record-end.json": `{"spec": {"blocks": [{"name": "b0"}, {"name": "b1"}], "owners": [{"machineUUID": "4c6f0001-0000-4000-8000-00000000000a"},
			{"machineUUID": "4c6f0001-0000-4000-8000-00000000000c"}]}, "status": {"retiredBlocks": [{"name": "b0"}]}}`,
		"pod.json":              `{"metadata": {"name": "relay-2", "uid": "pod-2"}}`,
		"call-relayepochs.json": `{"items": [{"spec": {"block": "b0", "podUID": "pod-1"}}, {"spec": {"block": "b1", "podUID": "pod-2"}}]}`,
	}
}

// d13Call judges the files beside a call that passes, and returns the
// results by kind and all reasons.
func d13Call(t *testing.T, files map[string]string) (map[string]string, string) {
	t.Helper()
	dir := t.TempDir()
	paths := map[string]string{}
	for name, text := range files {
		paths[filepath.Join(dir, name)] = text
	}
	labfake.WriteFiles(t, paths)
	judgeAs(t, filepath.Join(dir, "call"), m01Call("PASS"), nil)
	obs, err := D13Call(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var reasons []string
	for _, o := range obs {
		got[o.Kind] = string(o.Result)
		for _, r := range o.Reasons {
			reasons = append(reasons, string(r))
		}
	}
	return got, strings.Join(reasons, "\n")
}

func TestD13CallTransfer(t *testing.T) {
	const transfer = "d13-call-transfer"
	bad := map[string]struct{ file, old, new, reason string }{
		"refused":           {"transfer.txt", "transferred demo", "Pods still use demo", "the transfer got"},
		"no quarantine":     {"blockquarantines.json", "TransferInit", "LocalStateStale", "b0 has no TransferInit"},
		"other node":        {"blockquarantines.json", "worker-a", "worker-b", "b0 has no TransferInit"},
		"block not retired": {"record-end.json", `"retiredBlocks": [{"name": "b0"}]`, `"retiredBlocks": []`, "b0 is not Retired"},
		"other machine":     {"record-end.json", "00000000000c", "00000000000b", "the last not worker-c's machine"},
		"no owner":          {"worker-c.json", "00000000000C", "00000000000D", "the last not worker-c's machine"},
		"old block":         {"call-relayepochs.json", `"b1"`, `"b0"`, "relay-2 has b0, a block from before"},
		"unknown block":     {"call-relayepochs.json", `"b1"`, `"b2"`, `no EndpointOwnership has block "b2"`},
	}
	if got, reasons := d13Call(t, d13CallFiles()); !maps.Equal(got, map[string]string{transfer: "holds", "d13-call": "holds"}) {
		t.Errorf("a good run: %v, %s", got, reasons)
	}
	for name, tc := range bad {
		files := d13CallFiles()
		files[tc.file] = strings.Replace(files[tc.file], tc.old, tc.new, 1)
		if got, reasons := d13Call(t, files); got[transfer] != "fail" || got["d13-call"] != "holds" || !strings.Contains(reasons, tc.reason) {
			t.Errorf("%s: %v, %s; want %q", name, got, reasons, tc.reason)
		}
		// Cut evidence beside a violation leaves it a failure.
		other := "fence.json"
		files[other] = "{"
		if got, reasons := d13Call(t, files); got[transfer] != "fail" || !strings.Contains(reasons, tc.reason) || !strings.Contains(reasons, other) {
			t.Errorf("%s with %s cut: %v, %s", name, other, got, reasons)
		}
	}
	for name, text := range map[string]string{"record-before.json": `{}`, "worker-c.json": `[]`, "pod.json": `{}`, "call-relayepochs.json": `{}`, "blockquarantines.json": `{}`} {
		files := d13CallFiles()
		files[name] = text
		if got, reasons := d13Call(t, files); got[transfer] != "void" || !strings.Contains(reasons, name) {
			t.Errorf("%s is %s: %v, %s; want void", name, text, got, reasons)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d13CallFiles())) {
		for how, text := range map[string]string{"missing": "", "empty": "", "cut": d13CallFiles()[name][:9]} {
			files := d13CallFiles()
			files[name] = text
			if how == "missing" {
				delete(files, name)
			}
			if got, reasons := d13Call(t, files); got[transfer] != "void" || got["d13-call"] != "holds" || !strings.Contains(reasons, name) {
				t.Errorf("%s %s: %v, %s; want void", name, how, got, reasons)
			}
		}
	}
	files := d13CallFiles()
	for _, fence := range []string{`{}`, `{"stopped": "2026-12-27T10:00:00Z", "check": "no destroy in the log"}`} {
		files["fence.json"] = fence
		if got, _ := d13Call(t, files); !maps.Equal(got, map[string]string{"d13-call-precondition": "void"}) {
			t.Errorf("fence.json is %s: %v", fence, got)
		}
	}
	for stopped, want := range map[string]map[string]string{
		"relay\n":  {transfer: "holds", "d13-call": "fail"},
		"retire\n": {transfer: "fail", "d13-call": "void"},
		"ret":      {transfer: "void", "d13-call": "holds"}, // cut
	} {
		files := d13CallFiles()
		files["stopped-at"] = stopped
		delete(files, "pod.json")
		delete(files, "call-relayepochs.json")
		if got, reasons := d13Call(t, files); !maps.Equal(got, want) {
			t.Errorf("stopped at %q: %v, %s; want %v", stopped, got, reasons, want)
		}
	}
}

// judgeAs makes run and err the judgment of the call in dir until the test
// ends.
func judgeAs(t *testing.T, dir string, run runjson.Run, err error) {
	old := judgeCheck
	t.Cleanup(func() { judgeCheck = old })
	judgeCheck = func(d string) (runjson.Run, error) {
		if d != dir {
			t.Errorf("judged the call in %s, want %s", d, dir)
		}
		return run, err
	}
}

func m01Call(verdict string, reasons ...runjson.Reason) runjson.Run {
	return runjson.Run{CaseID: "M01", Files: []runjson.File{{ID: "tap-lm-worker-c-pcap"}}, Verdict: &runjson.Verdict{Value: runjson.VerdictValue(verdict), Reasons: reasons}}
}

// callThroughC judges the call alone; TestD13CallTransfer has it beside the
// transfer.
func TestD13CallCall(t *testing.T) {
	noTap, m02, notStarted := m01Call("PASS"), m01Call("PASS"), m01Call("PASS")
	noTap.Files, m02.CaseID, notStarted.NotStarted = nil, "M02", []runjson.Reason{"precondition/clock"}
	failNoTap, failM02 := m01Call("FAIL", "content/tone: silence"), m01Call("FAIL", "content/tone: silence")
	failNoTap.Files, failM02.CaseID = nil, "M02"
	for _, tc := range []struct {
		name, stopped string
		run           runjson.Run
		err           error
		want          runjson.JudgmentResult
	}{
		{name: "passes", run: m01Call("PASS"), want: "holds"},
		{name: "fails the oracle", run: m01Call("FAIL", "content/tone: silence"), want: "fail"},
		{name: "void", run: m01Call("INVALID"), want: "void"},
		{name: "not judged", run: m01Call("PASS"), err: errors.New("no capture"), want: "void"},
		{name: "not started", run: notStarted, want: "void"},
		{name: "without worker-c's tap", run: noTap, want: "void"},
		{name: "fails the oracle, without worker-c's tap", run: failNoTap, want: "void"},
		{name: "of another case", run: m02, want: "void"},
		{name: "of another case, fails the oracle", run: failM02, want: "void"},
		{name: "relay-2 no candidate", stopped: "relay", want: "fail"},
		{name: "stopped at retire", stopped: "retire", want: "void"},
	} {
		judgeAs(t, "call", tc.run, tc.err)
		if o := callThroughC("call", tc.stopped); o.Kind != "d13-call" || o.Result != tc.want {
			t.Errorf("%s: %+v, want %s", tc.name, o, tc.want)
		}
	}
}
