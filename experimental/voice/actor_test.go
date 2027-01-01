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

package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// actors returns the next of its Actors at each Get, and the last from then
// on. after is the error of Proxy once the worker answered.
type actors struct {
	next    []substrate.Actor
	resumed int
	after   error
}

func (c *actors) Get(context.Context, string) (substrate.Actor, error) {
	a := c.next[0]
	if len(c.next) > 1 {
		c.next = c.next[1:]
	}
	return a, nil
}

func (c *actors) Resume(_ context.Context, a substrate.Actor) (substrate.Actor, error) {
	c.resumed++
	a.State, a.Activation, a.WorkerUID = substrate.Running, "A", "pool"
	c.next = []substrate.Actor{a}
	return a, nil
}

func (c *actors) Proxy(_ context.Context, _ substrate.Actor, fn func(string) error) error {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t, err := wire.Decode(r.Body)
		if err != nil {
			http.Error(w, "bad turn", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(t)
	}))
	defer srv.Close()
	return errors.Join(fn(srv.URL), c.after)
}

func TestActorBackend(t *testing.T) {
	running := substrate.Actor{UID: "stable", State: substrate.Running, Activation: "A", WorkerUID: "pool"}
	suspended := substrate.Actor{UID: "stable", State: substrate.Suspended}
	crashed := substrate.Actor{UID: "stable", State: substrate.Crashed}
	replaced, restarted, moved := running, running, running
	replaced.UID = "other"
	restarted.Activation = "B"
	moved.WorkerUID = "other"
	for _, tc := range []struct {
		name    string
		actors  actors
		want    string
		resumed int
	}{
		{"running", actors{next: []substrate.Actor{running}}, "worker", 0},
		{"suspended", actors{next: []substrate.Actor{suspended}}, "worker", 1},
		{"crashed", actors{next: []substrate.Actor{crashed}}, "fallback", 0},
		{"new Actor under the name", actors{next: []substrate.Actor{replaced}}, "fallback", 0},
		{"replaced after Select", actors{next: []substrate.Actor{running, replaced}}, "fallback", 0},
		{"restarted after Select", actors{next: []substrate.Actor{running, restarted}}, "fallback", 0},
		{"moved after Select", actors{next: []substrate.Actor{running, moved}}, "fallback", 0},
		{"suspended after Select", actors{next: []substrate.Actor{running, suspended}}, "fallback", 0},
		{"changed after the answer", actors{next: []substrate.Actor{running}, after: errors.New("changed")}, "fallback", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := open(t, Config{Live: true})
			a, err := s.Begin(t.Context(), ActorBackend{Client: &tc.actors, Name: "a", UID: "stable"}, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			got, err := poll(t, s, a)
			a.Wait()
			if err != nil || got != tc.want || tc.actors.resumed != tc.resumed {
				t.Errorf("reply of the %q, %v after %d resumes, want the %s after %d", got, err, tc.actors.resumed, tc.want, tc.resumed)
			}
		})
	}
}
