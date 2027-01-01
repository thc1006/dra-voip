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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// fake is a Substrate and its voice-worker, with the one fault bad.
type fake struct {
	bad, fidelity string
	current       substrate.Actor
}

func (f *fake) Create(_ context.Context, name, template string) (substrate.Actor, error) {
	f.current = substrate.Actor{Name: name, Template: template, UID: "uid-a", Version: 1, State: substrate.Suspended}
	return f.current, nil
}

func (f *fake) Resume(_ context.Context, a substrate.Actor) (substrate.Actor, error) {
	a.State = substrate.Running
	a.Version++
	a.Activation = fmt.Sprintf("start-%d", a.Version)
	a.WorkerUID = fmt.Sprintf("pod-%d", a.Version)
	switch f.bad {
	case "old activation":
		a.Activation = "start-2"
	case "other snapshot":
		a.Snapshot = "other"
	}
	f.current = a
	return a, nil
}

func (f *fake) Suspend(_ context.Context, a substrate.Actor) (substrate.Actor, error) {
	a.State = substrate.Suspended
	a.Version++
	a.Generation++
	a.Fidelity = f.fidelity
	if f.bad == "lower fidelity" {
		a.Fidelity = substrate.Volumes
	}
	a.Snapshot = fmt.Sprintf("snapshot-%d", a.Generation)
	f.current = a
	return a, nil
}

func (f *fake) Replace(_ context.Context, _ substrate.Actor, name, template string) (substrate.Actor, error) {
	f.current = substrate.Actor{Name: name, Template: template, UID: "uid-b", Activation: "start-b", Version: 2, State: substrate.Running}
	if f.bad == "repeated activation" {
		f.current.Activation = "start-2"
	}
	return f.current, nil
}

// instance is process a, which keeps its memory over a MEMORY snapshot only,
// and process b of the second Actor.
func (f *fake) instance(a substrate.Actor) instance {
	id, n := "a", 1
	restored := a.Generation > 0
	switch {
	case a.UID == "uid-b" && f.bad != "old process":
		id = "b"
	case restored && f.fidelity == substrate.Memory && f.bad != "restart":
		n = 2
	case restored:
		id = "c"
	}
	if f.bad == "other requests" {
		n++
	}
	return instance{strings.Repeat(id, 32), n}
}

func (f *fake) Proxy(_ context.Context, a substrate.Actor, fn func(string) error) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/instance":
			_ = json.NewEncoder(w).Encode(f.instance(a))
		case "/turn":
			turn, err := wire.Decode(r.Body)
			if err != nil {
				http.Error(w, "bad turn", http.StatusBadRequest)
				return
			}
			if f.bad == "other epoch" {
				turn.Epoch++
			}
			_ = json.NewEncoder(w).Encode(turn)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	return fn(srv.URL)
}

// steps runs the lab against f and returns the steps of its rows, "!" added
// to a failed one.
func steps(t *testing.T, f *fake, mode string) ([]string, error) {
	t.Helper()
	var out bytes.Buffer
	l := lab{actors: f, prefix: "lab", template: "voice", runtime: "gvisor", mode: mode, fidelity: f.fidelity, out: json.NewEncoder(&out)}
	if f.bad == "lower fidelity" {
		l.fidelity = substrate.Memory
	}
	runErr := l.run(t.Context())
	if strings.Contains(out.String(), strings.Repeat("a", 32)) {
		t.Error("the name of the process is in the output")
	}
	var got []string
	for line := range strings.Lines(out.String()) {
		var row struct{ Stage, Result string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Result != "ok" {
			row.Stage += "!"
		}
		got = append(got, row.Stage)
	}
	return got, runErr
}

func TestSteps(t *testing.T) {
	const replaced = " replace instance-replacement turn-replacement proxy-replacement finish"
	for _, tc := range []struct{ name, mode, fidelity, want string }{
		{"memory", "normal", substrate.Memory,
			"create resume instance turn proxy suspend restore instance-restored turn-restored proxy-restored park" + replaced},
		{"volumes", "normal", substrate.Volumes,
			"create resume instance turn proxy suspend restore instance-restarted turn-restarted proxy-restarted park" + replaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := steps(t, &fake{fidelity: tc.fidelity}, tc.mode)
			if want := strings.Fields(tc.want); err != nil || !slices.Equal(got, want) {
				t.Errorf("steps = %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestFaults(t *testing.T) {
	for _, tc := range []struct{ bad, mode, failed string }{
		{"restart", "normal", "instance-restored"},
		{"other requests", "normal", "instance"},
		{"other epoch", "normal", "turn"},
		{"lower fidelity", "normal", "suspend"},
		{"old activation", "normal", "restore"},
		{"other snapshot", "normal", "restore"},
		{"old process", "normal", "instance-replacement"},
		{"repeated activation", "normal", "replace"},
	} {
		t.Run(tc.bad, func(t *testing.T) {
			got, err := steps(t, &fake{bad: tc.bad, fidelity: substrate.Memory}, tc.mode)
			if i := slices.Index(got, tc.failed+"!"); err == nil || i < 0 || slices.Contains(got, "finish") {
				t.Errorf("steps = %q, %v, want %s to fail", got, err, tc.failed)
			}
		})
	}
}
