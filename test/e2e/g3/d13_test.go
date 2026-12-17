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
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

const (
	d13Applied  = `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}]}}`
	d13Conflict = `{"nodeName":"w","machineUUID":"new","reason":"ForeignMachine"}`
)

// writeD13 writes the files of a run of d13.sh in which the node of
// machine new refused the record of machine old with a conflict.
func writeD13(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"node.json":            `{"metadata":{"name":"w"},"status":{"nodeInfo":{"systemUUID":"new"}}}`,
		"eo-applied.json":      d13Applied,
		"eo-after.json":        `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}]},"status":{"conflicts":[` + d13Conflict + `]}}`,
		"node-pod-before.json": `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
		"node-pod.json":        `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2}]}}`,
		"node-previous.log":    "dra-voip-node: record r: reconcile row 3: the record is not served\n",
		"slices-watch.json": `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"other"}]}}}`,
		"watch-whole": "",
	}
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestD13(t *testing.T) {
	after := func(status string) string {
		return `{"spec":{"owners":[{"nodeName":"w","machineUUID":"old"}],"blocks":[{"name":"b1"}],"conflictAck":0},"status":` + status + `}`
	}
	tests := []struct {
		name, file, content string
		want                []runjson.JudgmentResult
	}{
		{name: "refused with a conflict", want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds"}},
		{name: "same machine", file: "eo-applied.json", content: `{"spec":{"owners":[{"nodeName":"w","machineUUID":"new"}],"blocks":[{"name":"b1"}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "node never stopped", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "one stop", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":1}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "stops before the record", file: "node-pod-before.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "another Pod", file: "node-pod-before.json", content: `{"metadata":{"uid":"p0"},"status":{"containerStatuses":[{"name":"node","restartCount":0}]}}`,
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "stopped for another reason", file: "node-previous.log", content: "dra-voip-node: self check failed\n",
			want: []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "row 3 before the last stop", file: "node-previous.log",
			content: "periodic round failed: reconcile row 3: the record is not served\ndra-voip-node: self check failed\n",
			want:    []runjson.JudgmentResult{"void", "holds", "holds", "holds"}},
		{name: "killed without a message", file: "node-pod.json", content: `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,` +
			`"lastState":{"terminated":{"exitCode":137}}}]}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "holds"}},
		{name: "no conflict", file: "eo-after.json", content: after(`{}`), want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "two conflicts", file: "eo-after.json", content: after(`{"conflicts":[` + d13Conflict + `,` + d13Conflict + `]}`),
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "conflict acked", file: "eo-after.json", content: `{"spec":{"owners":[{"nodeName":"w"}],"conflictAck":1},"status":{"conflicts":[` + d13Conflict + `]}}`,
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "another reason", file: "eo-after.json", content: after(`{"conflicts":[{"nodeName":"w","machineUUID":"new","reason":"DuplicateIdentity"}]}`),
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "another node's", file: "eo-after.json", content: after(`{"conflicts":[{"nodeName":"w2","machineUUID":"new","reason":"ForeignMachine"}]}`),
			want: []runjson.JudgmentResult{"holds", "fail", "holds", "holds"}},
		{name: "published without a taint", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1"}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds"}},
		{name: "published Quarantined", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Quarantined","effect":"NoSchedule"}]}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds"}},
		{name: "published Frozen", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1","taints":[{"key":"dra.voip/state","value":"Frozen","effect":"NoSchedule"}]}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds"}},
		{name: "published in a middle version only", file: "slices-watch.json", content: `{"type":"ADDED","object":{"metadata":{"name":"s"},"spec":{"devices":[]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"b1"}]}}}` + "\n" +
			`{"type":"MODIFIED","object":{"metadata":{"name":"s"},"spec":{"devices":[{"name":"other"}]}}}`,
			want: []runjson.JudgmentResult{"holds", "holds", "fail", "holds"}},
		{name: "watch ended early", file: "watch-whole", want: []runjson.JudgmentResult{"holds", "holds", "void", "holds"}},
		{name: "record written", file: "eo-after.json", content: after(`{"generation":1,"conflicts":[` + d13Conflict + `]}`),
			want: []runjson.JudgmentResult{"holds", "holds", "holds", "fail"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeD13(t)
			if tt.file != "" {
				edit(t, dir, tt.file, tt.content)
			}
			obs, err := D13(dir)
			if err != nil {
				t.Fatal(err)
			}
			var got []runjson.JudgmentResult
			for _, o := range obs {
				got = append(got, o.Result)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("D13() = %v (%+v), want %v", got, obs, tt.want)
			}
		})
	}
	// The termination message names row 3 when the log of the last run is gone.
	dir := writeD13(t)
	edit(t, dir, "node-previous.log", "-")
	edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,`+
		`"lastState":{"terminated":{"exitCode":1,"message":"record r: reconcile row 3: the record is not served"}}}]}}`)
	if obs, err := D13(dir); err != nil || obs[0].Result != "holds" {
		t.Errorf("row 3 in the termination message: %+v, %v", obs, err)
	}
	// The termination message, when there is one, is the last stop's reason.
	edit(t, dir, "node-previous.log", "dra-voip-node: record r: reconcile row 3: the record is not served\n")
	edit(t, dir, "node-pod.json", `{"metadata":{"uid":"p1"},"status":{"containerStatuses":[{"name":"node","restartCount":2,`+
		`"lastState":{"terminated":{"exitCode":1,"message":"self check failed"}}}]}}`)
	if obs, err := D13(dir); err != nil || obs[0].Result != "void" {
		t.Errorf("another termination message: %+v, %v", obs, err)
	}
	dir = writeD13(t)
	edit(t, dir, "node-pod.json", "")
	if _, err := D13(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("D13() without node-pod.json: %v, want ErrNotExist", err)
	}
}
