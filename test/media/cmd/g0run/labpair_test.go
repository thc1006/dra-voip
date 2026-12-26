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
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0b"
)

const pairRunID = "20261225T040000Z-ab12"

func TestLabPair(t *testing.T) {
	old := runPair
	t.Cleanup(func() { runPair = old })
	var got g0b.Pair
	var fail error
	runPair = func(_ context.Context, d g0b.Deps, dir, runID string, p g0b.Pair) error {
		if len(d.Topology.Relays) != 1 || d.Topology.Relays[0].MediaMin != 2048 || !filepath.IsAbs(dir) || runID != pairRunID {
			t.Errorf("RunPair on relays %+v in %s as %s; want the block of -g2, an absolute path and -run-id", d.Topology.Relays, dir, runID)
		}
		got = p
		return fail
	}
	t.Setenv("HOME", t.TempDir())
	g2 := t.TempDir()
	for name, body := range map[string]string{
		"endpointownerships.json": `{"items": [{"spec": {"blocks": [{"name": "b1", "advertisedIP": "10.77.0.11", "mediaFirst": 2048,
			"mediaLast": 2055, "gateIngress": {"port": 16500}, "kamailioSetID": 1001}]}}]}`,
		"relayepochs.json": `{"items": [{"spec": {"block": "b1"}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(g2, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"lab-pair", "-g2", g2, "-state", t.TempDir(), "-out", "o", "-run-id", pairRunID, "-hold", "90s"}
	call := g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}
	for _, tc := range []struct {
		more []string
		want g0b.Pair
	}{
		{nil, g0b.Pair{Call: call, Hold: 90 * time.Second}},
		{[]string{"-talk", "2s"}, g0b.Pair{Call: call, Hold: 90 * time.Second, VAD: true, Talk: 2 * time.Second}},
		{[]string{"-talk", "0s", "-caller", "ua-c", "-callee", "ua-d", "-duration", "5s"},
			g0b.Pair{Call: g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Second}, Hold: 90 * time.Second, VAD: true}},
	} {
		var stderr bytes.Buffer
		if rc := run(append(args[:len(args):len(args)], tc.more...), &bytes.Buffer{}, &stderr); rc != 0 || got != tc.want {
			t.Errorf("lab-pair %q exited %d with %+v, want %+v; %s", tc.more, rc, got, tc.want, stderr.String())
		}
	}
	fail = errors.New("ua-b exited with 1")
	var stderr bytes.Buffer
	if rc := run(args, &bytes.Buffer{}, &stderr); rc != 1 || !strings.Contains(stderr.String(), fail.Error()) {
		t.Errorf("a failed run: exit %d, %s; want 1 and why", rc, stderr.String())
	}
	for _, args := range [][]string{args[:len(args)-2], append(args[:len(args):len(args)], "-talk", "-1s"), append(args[:len(args):len(args)], "x"),
		{"lab-pair", "-g2", g2, "-state", "s", "-out", "o", "-hold", "90s", "-run-id", "x"}} {
		if rc := run(args, &bytes.Buffer{}, &stderr); rc != 2 {
			t.Errorf("%q exited %d, want 2", args, rc)
		}
	}
}
