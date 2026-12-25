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

package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestNotePods(t *testing.T) {
	pods := `{"items": [{"kind": "Pod", "metadata": {"name": "vc", "namespace": "dra-voip-system",
		"labels": {"app.kubernetes.io/name": "voip-controller"}},
		"spec": {"containers": [{"name": "c", "args": ["--relay-start-deadline=120s"]}]}}]}`
	for _, holds := range []bool{false, true} {
		dir := t.TempDir()
		var r g1.VariantRun
		if _, err := notePods(&r, dir, []byte(pods), nil, nil, holds); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(dir, "record", "pods.json")); err != nil || string(b) != pods {
			t.Errorf("record/pods.json = %q, %v, want the snapshot", b, err)
		}
		if got := slices.ContainsFunc(r.Observations, func(o g1.Observation) bool { return o.Kind == "g3-start-deadline" && o.Result == "void" }); got != holds {
			t.Errorf("holding a relay %v: a void g3-start-deadline is %v, want %v", holds, got, holds)
		}
	}
}

func TestNoteNode(t *testing.T) {
	dir := t.TempDir()
	info, err := debug.ParseBuildInfo("dep\ttags.cncf.io/container-device-interface\tv1.1.0\th1:x=\n")
	if err != nil {
		t.Fatal(err)
	}
	log := "starting\n" + `dravoip-event {"process": "P1", "kind": "self-check", "data": {"netns": "host"}}` + "\n"
	var r g1.VariantRun
	if err := noteNode(&r, dir, "w", info, []byte(log)); err != nil {
		t.Fatal(err)
	}
	if r.CDI.Containerd["w"] != "v1.1.0" || len(r.DRAVoIP.SelfChecks) != 1 || r.DRAVoIP.SelfChecks[0].Process != "P1" {
		t.Errorf("CDI %v and self-checks %+v, want v1.1.0 on w and P1's", r.CDI.Containerd, r.DRAVoIP.SelfChecks)
	}
	for _, f := range []string{"record/containerd-w.txt", "record/dra-voip-node-w.log"} {
		if !slices.ContainsFunc(r.Files, func(rf runjson.File) bool { return string(rf.Path) == f }) {
			t.Errorf("files %+v lack %s", r.Files, f)
		}
	}
}
