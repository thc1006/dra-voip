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

package substrate

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// TestMain is kubectl-ate when the test runs itself as one of its commands.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "get":
			fmt.Fprintln(os.Stderr, "Error: no such Actor")
			os.Exit(1)
		case "proxy":
			serveProxy()
		}
	}
	os.Exit(m.Run())
}

const (
	actorUID   = "d142f9b1-fc69-4383-9bd1-ce18771ea58d"
	workerUID  = "1d08052b-c2e1-443d-b493-70cdadc1f03d"
	activation = "8b2a5bab-d689-40fc-80b7-3fcde19d4f9c"
	snapshotID = "5a5b8acd-49e5-4a91-95eb-fdbb28c70165"

	worker = `{"workerNamespace":"workers","workerPool":"voice-gvisor","workerPodUid":"` + workerUID + `",
		"actorActivationUid":"` + activation + `","sandboxRuntime":{"sandboxClass":"gvisor"}}`
	stored = `{"uuid":"` + snapshotID + `","owner":"SNAPSHOT_OWNER_ACTOR","generation":2,"fidelity":"SNAPSHOT_FIDELITY_MEMORY",
		"sandboxRuntime":{"sandboxClass":"gvisor"},"durableSnapshot":{"state":"SNAPSHOT_STORAGE_STATE_COMPLETED"}}`
)

var lab = Client{Atespace: "demo", Pool: "voice-gvisor", Namespace: "workers", Runtime: "gvisor"}

// actorJSON is Actor demo-a in the form of the API definition. A suspended
// one later than version 1 has the snapshot of generation 2.
func actorJSON(state string, version int) string {
	gen, w, s := 1, "null", ""
	if state == Running {
		w = worker
	}
	if state == Suspended && version > 1 {
		gen, s = 2, stored
	}
	return fmt.Sprintf(`{"metadata":{"uid":%q,"name":"demo-a","atespace":"demo","version":"%d"},
		"actorTemplate":{"name":"voice","atespace":"demo"},
		"status":{"state":%q,"lastAssignedGeneration":%d,"snapshots":[%s],"workerAssignment":%s}}`,
		actorUID, version, state, gen, s, w)
}

func TestParse(t *testing.T) {
	running, suspended := actorJSON(Running, 2), actorJSON(Suspended, 3)
	got, err := lab.parse("demo-a", []byte(running))
	want := Actor{Atespace: "demo", Name: "demo-a", UID: actorUID, Template: "voice", State: Running, Version: 2, Generation: 1,
		WorkerUID: workerUID, Activation: activation, Pool: "voice-gvisor", Namespace: "workers", Runtime: "gvisor"}
	if err != nil || got != want {
		t.Errorf("running Actor = %+v, %v, want %+v", got, err, want)
	}
	got, err = lab.parse("demo-a", []byte(suspended))
	want = Actor{Atespace: "demo", Name: "demo-a", UID: actorUID, Template: "voice", State: Suspended, Version: 3, Generation: 2,
		Snapshot: snapshotID, Fidelity: Memory}
	if err != nil || got != want {
		t.Errorf("suspended Actor = %+v, %v, want %+v", got, err, want)
	}
	for _, tc := range []struct{ name, in, old, new string }{
		{"not JSON", running, "}}", "}"},
		{"other name", running, "demo-a", "demo-b"},
		{"other atespace", running, `"atespace":"demo"`, `"atespace":"other"`},
		{"no UID", running, actorUID, ""},
		{"version zero", running, `"version":"2"`, `"version":"0"`},
		{"no version", running, `"version":"2"`, `"x":"2"`},
		{"being deleted", running, `"version"`, `"deleteTime":"2027-01-01T00:00:00Z","version"`},
		{"no worker", running, worker, "null"},
		{"no activation", running, "actorActivationUid", "x"},
		{"no worker UID", running, "workerPodUid", "x"},
		{"other namespace", running, `"workers"`, `"elsewhere"`},
		{"other pool", running, "voice-gvisor", "another"},
		{"other runtime", running, `"gvisor"`, `"microvm"`},
		{"between states", running, Running, "ACTOR_STATE_SUSPENDING"},
		{"suspended with a worker", running, Running, Suspended},
		{"two snapshots", suspended, stored, stored + "," + stored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := strings.ReplaceAll(tc.in, tc.old, tc.new)
			if got, err := lab.parse("demo-a", []byte(in)); err == nil || in == tc.in {
				t.Errorf("parse(%s) = %+v, want an error", in, got)
			}
		})
	}
}

func TestParseSnapshot(t *testing.T) {
	suspended := actorJSON(Suspended, 3)
	for _, tc := range []struct{ name, old, new string }{
		{"pending upload", "COMPLETED", "PENDING"},
		{"snapshot of a tag", "OWNER_ACTOR", "OWNER_TAG"},
		{"unknown fidelity", "FIDELITY_MEMORY", "FIDELITY_NONE"},
		{"other runtime", "gvisor", "microvm"},
		{"old generation", `"generation":2`, `"generation":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := lab.parse("demo-a", []byte(strings.ReplaceAll(suspended, tc.old, tc.new)))
			if err != nil || got.UID != actorUID || got.Snapshot != "" || got.Fidelity != "" {
				t.Errorf("parse() = %+v, %v, want the Actor without a snapshot", got, err)
			}
		})
	}
}

func FuzzParse(f *testing.F) {
	f.Add(actorJSON(Running, 2))
	f.Add(actorJSON(Suspended, 3))
	f.Add(actorJSON(Crashed, 4))
	f.Fuzz(func(t *testing.T, in string) {
		a, err := lab.parse("demo-a", []byte(in))
		if err != nil {
			return
		}
		if a.Name != "demo-a" || a.Atespace != "demo" || a.UID == "" || a.Version <= 0 {
			t.Errorf("parse(%q) = %+v, without its identity", in, a)
		}
		if running := a.State == Running; running != (a.Activation != "") || running != (a.WorkerUID != "") || running != (a.Pool == lab.Pool) {
			t.Errorf("parse(%q) = %+v, want a worker if and only if it runs", in, a)
		}
	})
}

func TestGetNames(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Client
	}{
		{"--flag", lab},
		{"bad/name", lab},
		{"", lab},
		{"demo-a", Client{Atespace: "-A", Pool: "p", Namespace: "n", Runtime: "gvisor"}},
		{"demo-a", Client{Atespace: "demo", Pool: "p", Namespace: "n", Runtime: "runc"}},
	} {
		if _, err := tc.c.Get(t.Context(), tc.name); err == nil || strings.Contains(err.Error(), "get actor") {
			t.Errorf("Get(%q) of %+v = %v, want a refusal before the command", tc.name, tc.c, err)
		}
	}
}

func TestGetNamesCause(t *testing.T) {
	c := lab
	var err error
	if c.Binary, err = os.Executable(); err != nil {
		t.Fatal(err)
	}
	if a, err := c.Get(t.Context(), "demo-a"); err == nil || !strings.Contains(err.Error(), "no such Actor") {
		t.Errorf("Get() = %+v, %v, want the error of kubectl-ate", a, err)
	}
}
