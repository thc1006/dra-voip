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

package m04

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// passing copies testdata/pass to a new directory and adds what is too
// large or binary to keep there: relay-1's journal with call A's offer
// answered ok, and each UA's recording of the other's tone for the whole
// call.
func passing(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/pass")); err != nil {
		t.Fatal(err)
	}
	offers(t, filepath.Join(dir, "ng-relay-1.journal"), "a1")
	record(t, filepath.Join(dir, "call-a"), CallA)
	return dir
}

// offers writes a gate journal at path with the offer of each of calls
// answered ok.
func offers(t *testing.T, path string, calls ...string) {
	t.Helper()
	j, err := journal.Create(path, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		for _, r := range []journal.Record{{Kind: journal.Request, ID: c, CallID: c}, {Kind: journal.Reply, ID: c, CallID: c, Result: "ok"}} {
			if err := j.Reserve(1); err != nil || j.Append(r) != nil {
				t.Fatal("journal: cannot append", r)
			}
		}
	}
	if err := errors.Join(j.Close(), os.Truncate(path, journal.Size)); err != nil {
		t.Fatal(err)
	}
}

// record writes, for each UA of call c in dir, a recording of the
// other's tone for the whole call.
func record(t *testing.T, dir string, c g0a.Call) {
	t.Helper()
	for ua, of := range map[string]string{c.Caller: c.Callee, c.Callee: c.Caller} {
		u, err := topology.G0a().UA(of)
		if err != nil {
			t.Fatal(err)
		}
		// A second has whole cycles of every tone, so it repeats.
		second := tone.Sine(tone.Frequencies[u.Tone], g0a.ToneAmplitude, 0, 8000, 8000)
		rec := filepath.Join(dir, ua, "out", filepath.Base(g0a.RecFile))
		if err := wav.Write(rec, 8000, slices.Repeat(second, int(c.Duration.Seconds()))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrecondition(t *testing.T) {
	t.Parallel()
	r, err := Read(passing(t))
	if err != nil {
		t.Fatal(err)
	}
	av, ok := r.Available("b2")
	if want := r.Add.Add(10 * time.Second); !ok || !av.Equal(want) {
		t.Fatalf("Available(b2) = %v, %v; want %v", av, ok, want)
	}
	if at, ok := r.Available("b9"); ok {
		t.Errorf("Available(b9) = %v, want none", at)
	}
	early := r
	early.Add = av.Add(time.Second)
	if at, ok := early.Available("b2"); ok {
		t.Errorf("Available(b2) of an event before add-block = %v, want none", at)
	}
	for _, d := range []string{`{"block":"b2","from":"","to":"Quarantined"}`, `{"block":"b2","from":"Cleaning","to":"Available"}`} {
		other := r
		other.HolderEvents = []events.Event{{Kind: "block-state", Realtime: av.UnixNano(), Data: json.RawMessage(d)}}
		if at, ok := other.Available("b2"); ok {
			t.Errorf("Available(b2) with only the event %s = %v, want none", d, at)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(r *Run, av *time.Time)
		want   string // in the error; "" for none
	}{
		{name: "passes", change: func(*Run, *time.Time) {}},
		{name: "A ends before the addition", change: func(r *Run, av *time.Time) {
			r.Add = r.Add.Add(140 * time.Second)
			*av = r.Add.Add(10 * time.Second)
		}, want: "call A ended at 12:02:31.000"},
		{name: "A ends too soon after block 2", change: func(_ *Run, av *time.Time) { *av = av.Add(130 * time.Second) },
			want: "before 12:02:56.000"},
		{name: "A set up after the addition", change: func(r *Run, _ *time.Time) { r.Add = r.Add.Add(-20 * time.Second) },
			want: "call A was set up at 12:00:01.110, not before add-block at 12:00:01.000"},
		// Read made relay-1 the holder, so relay-2's check passes.
		{name: "worker-b, A set up after the addition", change: func(r *Run, _ *time.Time) { r.Variant, r.Add = WorkerB, r.Add.Add(-20*time.Second) },
			want: "call A was set up at 12:00:01.110"},
		{name: "A on another relay", change: func(r *Run, _ *time.Time) { r.Journal = r.Journal[:0] },
			want: "the journal has no request of call a1"},
		{name: "relay-1 on another block", change: func(r *Run, _ *time.Time) {
			r.Claim.Status.Allocation.Devices.Results[0].Device = "b3"
		}, want: "does not hold block 1's device b1"},
		{name: "relay-1 not Registrable", change: func(r *Run, _ *time.Time) { r.Relay.Status.Node.Phase = "Draining" },
			want: `relay-1's RelayEpoch is "Draining"`},
		{name: "block 2 there before", change: func(r *Run, _ *time.Time) {
			r.Inventory[0].Spec.Blocks = append(r.Inventory[0].Spec.Blocks, r.Inventory[1].Spec.Blocks[0])
		}, want: "demo.10.89.0.3 has 2 blocks before the addition"},
		{name: "another record with 2 blocks", change: func(r *Run, _ *time.Time) {
			r.Inventory[1].Spec.Blocks = append(r.Inventory[1].Spec.Blocks, v1alpha1.BlockEntry{Name: "b4"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := Read(r.Dir)
			if err != nil {
				t.Fatal(err)
			}
			at := av
			tc.change(&r, &at)
			err = r.Precondition(at)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("Precondition() = %v, want %q", err, tc.want)
			}
		})
	}
}

// With relay-1's journal cut, call A went through relay-1 only if both
// sides' audio is in block 1 and the journal does not show its offer refused.
func TestThrough(t *testing.T) {
	block := v1alpha1.BlockEntry{Name: "b1", AdvertisedIP: "10.89.0.3", MediaFirst: 1100, MediaLast: 1355}
	relay := v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Block: "b1"}}
	at := func(port uint16) sipmsg.SDP {
		return sipmsg.SDP{ConnAddr: netip.MustParseAddr("10.89.0.3"), Audio: &sipmsg.Media{Port: port}}
	}
	cut := errors.New("ng.journal is cut")
	offer := []journal.Record{{Kind: journal.Request, ID: "1", CallID: "a"}, {Kind: journal.Reply, ID: "1", CallID: "a", Result: "error"}}
	for _, tc := range []struct {
		name           string
		cut            error
		caller, callee uint16
		journal        []journal.Record
		want           string
	}{
		{"both in block 1", cut, 1100, 1102, nil, ""},
		{"the caller is not", cut, 1400, 1102, nil, "is cut"},
		{"the callee is not", cut, 1100, 1402, nil, "is cut"},
		{"the journal is whole", nil, 1100, 1102, nil, "no request of call a"},
		{"no reply before the cut", cut, 1100, 1102, offer[:1], ""},
		{"refused before the cut", cut, 1100, 1102, offer, `answered the offer of call a with "error"`},
		{"refused before the cut, the callee is not", cut, 1100, 1402, offer, `answered the offer of call a with "error"`},
	} {
		r := Run{Relay: relay, Cut: tc.cut, Journal: tc.journal, Inventory: []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{block}}}}}
		err := r.through(g2.Sides{CallID: "a", Caller: at(tc.caller), Callee: at(tc.callee)})
		if (err != nil) != (tc.want != "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: through() = %v, want %q", tc.name, err, tc.want)
		}
	}
}

// write writes each of files, a name in dir, with its content.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, s := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// edit rewrites file name of dir with change.
func edit(t *testing.T, dir, name string, change func(string) string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(change(string(b))), 0o644); err != nil {
		t.Fatal(err)
	}
}
