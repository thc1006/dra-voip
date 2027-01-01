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
	"context"
	"slices"
	"strings"
	"testing"
)

// fake answers the verbs of kubectl-ate from a list of Actors as JSON.
type fake struct {
	t       *testing.T
	current string
	after   map[string]string // the Actor that a verb leaves
	verbs   []string
	flags   map[string][]string
}

func (f *fake) client() Client {
	c := lab
	c.output = func(_ context.Context, args ...string) ([]byte, error) {
		if !slices.Equal(args[1:7], []string{"actor", "demo-a", "-a", "demo", "-o", "json"}) {
			f.t.Errorf("kubectl-ate %q", args)
		}
		verb := args[0]
		f.verbs = append(f.verbs, verb)
		if next, ok := f.after[verb]; ok {
			f.current = next
			f.flags[verb] = args[7:]
		}
		return []byte(f.current), nil
	}
	return c
}

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	f := &fake{t: t, flags: map[string][]string{}, after: map[string]string{
		"create": actorJSON(Suspended, 1), "resume": actorJSON(Running, 2), "suspend": actorJSON(Suspended, 3)}}
	c := f.client()
	fresh, err := c.Create(ctx, "demo-a", "voice")
	if err != nil {
		t.Fatal(err)
	}
	running, err := c.Resume(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	parked, err := c.Suspend(ctx, running)
	if err != nil || parked.Snapshot != snapshotID || parked.Generation != 2 {
		t.Fatalf("Suspend() = %+v, %v, want snapshot %s", parked, err, snapshotID)
	}
	if want := []string{"create", "get", "get", "resume", "get", "get", "suspend", "get"}; !slices.Equal(f.verbs, want) {
		t.Errorf("verbs = %q, want %q", f.verbs, want)
	}
	if got := f.flags["create"]; !slices.Equal(got, []string{"--template", "voice"}) {
		t.Errorf("flags of create = %q", got)
	}
	if got := f.flags["suspend"]; !slices.Equal(got, []string{"--mode=sync"}) {
		t.Errorf("flags of suspend = %q", got)
	}

	f.verbs = nil
	if _, err := c.Suspend(ctx, running); err == nil {
		t.Error("Suspend of an Actor that changed since was accepted")
	}
	if _, err := c.Resume(ctx, running); err == nil {
		t.Error("Resume of a running Actor was accepted")
	}
	if _, err := c.Suspend(ctx, parked); err == nil {
		t.Error("Suspend of a suspended Actor was accepted")
	}
	if _, err := c.Replace(ctx, running, "demo-b", "voice"); err == nil {
		t.Error("Replace of a running Actor was accepted")
	}
	if _, err := c.Replace(ctx, parked, "demo-a", "voice"); err == nil {
		t.Error("Replace under the same name was accepted")
	}
	if _, err := c.Create(ctx, "demo-a", "--tag"); err == nil {
		t.Error("Create from template --tag was accepted")
	}
	if !slices.Equal(f.verbs, []string{"get"}) {
		t.Errorf("refused calls ran %q, want one get", f.verbs)
	}
}

func TestSuspendRefuses(t *testing.T) {
	good := actorJSON(Suspended, 3)
	for _, tc := range []struct{ name, left string }{
		{"pending upload", strings.ReplaceAll(good, "COMPLETED", "PENDING")},
		{"old generation", strings.ReplaceAll(good, `eneration":2`, `eneration":1`)},
		{"other UID", strings.ReplaceAll(good, actorUID, workerUID)},
		{"other template", strings.ReplaceAll(good, `"name":"voice"`, `"name":"other"`)},
		{"same version", strings.ReplaceAll(good, `"version":"3"`, `"version":"2"`)},
		{"crash", actorJSON(Crashed, 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{t: t, flags: map[string][]string{}, current: actorJSON(Running, 2), after: map[string]string{"suspend": tc.left}}
			c := f.client()
			a, err := c.Get(t.Context(), "demo-a")
			if err != nil {
				t.Fatal(err)
			}
			if b, err := c.Suspend(t.Context(), a); err == nil {
				t.Errorf("Suspend() = %+v, want an error", b)
			}
		})
	}
}

// TestReplace has two Actors: the old one stays crashed while demo-b starts.
func TestReplace(t *testing.T) {
	second := func(state string, version int) string {
		return strings.NewReplacer("demo-a", "demo-b", actorUID, workerUID).Replace(actorJSON(state, version))
	}
	old := actorJSON(Crashed, 4)
	var b string
	c := lab
	c.output = func(_ context.Context, args ...string) ([]byte, error) {
		switch {
		case args[2] == "demo-a" && args[0] == "get":
			return []byte(old), nil
		case args[0] == "create":
			b = second(Suspended, 1)
		case args[0] == "resume":
			b = second(Running, 2)
		}
		return []byte(b), nil
	}
	crashed, err := c.Get(t.Context(), "demo-a")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Replace(t.Context(), crashed, "demo-b", "voice")
	if err != nil || got.Name != "demo-b" || got.UID != workerUID || got.State != Running {
		t.Errorf("Replace() = %+v, %v, want demo-b running", got, err)
	}
}
