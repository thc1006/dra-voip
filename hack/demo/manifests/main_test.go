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
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const (
	worker, worker2   = "dravoip-g1-demo-worker", "dravoip-g1-demo-worker2"
	machine, machine2 = "6f1c2a4e-9b3d-4e8a-a1f0-2c5d7e9b0a13", "0d3e5b7a-2c4f-4a6b-9e8d-1f3a5c7e9b20"
)

var args = []string{"-node", worker + "," + worker2, "-ip", "10.89.0.3,10.89.0.4", "-machine-uuid", machine + "," + machine2}

func TestManifests(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := cli(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	docs := strings.Split(strings.TrimPrefix(stdout.String(), "---\n"), "---\n")
	if len(docs) != 2 {
		t.Fatalf("%d documents", len(docs))
	}
	var eo, eo2 v1alpha1.EndpointOwnership
	for i, o := range []any{&eo, &eo2} {
		if err := yaml.UnmarshalStrict([]byte(docs[i]), o); err != nil {
			t.Fatalf("document %d: %v", i, err)
		}
	}

	e := eo.Spec.Blocks[0]
	_, err := endpoint.ParseBlockEntry(eo.Spec, e)
	if err != nil || eo.Name != "demo.10.89.0.3" || e.GateIngress.Port != 25001 || e.RelayBackend.BindIP != "127.0.0.1" {
		t.Errorf("record %+v, %v", eo, err)
	}
	if o := eo.Spec.Owners; len(o) != 1 || o[0].NodeName != worker || o[0].MachineUUID != machine || o[0].Incarnation != 1 || o[0].Reason != "enroll" {
		t.Errorf("owners %+v", o)
	}
	if o := eo2.Spec.Owners; eo2.Name != "demo.10.89.0.4" || len(o) != 1 || o[0].NodeName != worker2 || o[0].MachineUUID != machine2 {
		t.Errorf("second record %s, owners %+v", eo2.Name, o)
	}
}

// With -baseline the blocks are the same but for who grants them, and so
// their names.
func TestManifestsBaseline(t *testing.T) {
	var eos [2]v1alpha1.EndpointOwnership
	for i, more := range [][]string{nil, {"-baseline"}} {
		var stdout, stderr bytes.Buffer
		if rc := cli(slices.Concat([]string{"-seed", "7"}, more, args), &stdout, &stderr); rc != 0 {
			t.Fatalf("exit %d, stderr %q", rc, stderr.String())
		}
		if err := yaml.UnmarshalStrict([]byte(strings.Split(strings.TrimPrefix(stdout.String(), "---\n"), "---\n")[0]), &eos[i]); err != nil {
			t.Fatal(err)
		}
	}
	dra, b := eos[0].Spec.Blocks[0], eos[1].Spec.Blocks[0]
	if _, err := endpoint.ParseBlockEntry(eos[1].Spec, b); err != nil || b.Authority != "baseline" || b.Name == dra.Name {
		t.Errorf("block %+v, %v, want one of authority baseline with a name other than %s", b, err, dra.Name)
	}
	if b.Name, b.Authority = dra.Name, dra.Authority; b != dra {
		t.Errorf("block %+v, want but for the name and the authority %+v", b, dra)
	}
}

// Each worker's second block takes the next media ports and the next
// gate and backend ports.
func TestManifestsBlocks(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := cli(append([]string{"-blocks", "2"}, args...), &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	var eo v1alpha1.EndpointOwnership
	if err := yaml.UnmarshalStrict([]byte(strings.Split(strings.TrimPrefix(stdout.String(), "---\n"), "---\n")[0]), &eo); err != nil {
		t.Fatal(err)
	}
	if len(eo.Spec.Blocks) != 2 {
		t.Fatalf("%d blocks, want 2", len(eo.Spec.Blocks))
	}
	e := eo.Spec.Blocks[1]
	_, err := endpoint.ParseBlockEntry(eo.Spec, e)
	if err != nil || e.Name == eo.Spec.Blocks[0].Name || e.MediaFirst != 20256 || e.MediaLast != 20511 ||
		e.GateIngress.Port != 25002 || e.RelayBackend.Port != 26002 {
		t.Errorf("second block %+v, %v", e, err)
	}
}

// TestManifestsCollisions places every generated block, in order, through
// the planner's collision check.
func TestManifestsCollisions(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := cli(append([]string{"-blocks", "8"}, args...), &stdout, &stderr); rc != 0 {
		t.Fatalf("exit %d, stderr %q", rc, stderr.String())
	}
	var placed []endpoint.Placed
	for _, doc := range strings.Split(strings.TrimPrefix(stdout.String(), "---\n"), "---\n") {
		var eo v1alpha1.EndpointOwnership
		if err := yaml.UnmarshalStrict([]byte(doc), &eo); err != nil {
			t.Fatal(err)
		}
		for _, e := range eo.Spec.Blocks {
			b, err := endpoint.ParseBlockEntry(eo.Spec, e)
			if err != nil {
				t.Fatal(err)
			}
			p := endpoint.Placed{Node: eo.Spec.Owners[0].NodeName, Name: e.Name, Block: b}
			if cs := endpoint.Collisions(placed, nil, p); len(cs) > 0 {
				t.Errorf("block %s of %s, set %d: %v; want no collision", e.Name, eo.Name, e.KamailioSetID, cs)
			}
			placed = append(placed, p)
		}
	}
	if len(placed) != 16 {
		t.Errorf("%d blocks, want 16", len(placed))
	}
}

// run returns the output of manifests with args, its owners' times masked.
func run(t *testing.T, args ...string) string {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if rc := cli(args, &stdout, &stderr); rc != 0 {
		t.Fatalf("%q: exit %d, stderr %q", args, rc, stderr.String())
	}
	return regexp.MustCompile(`(?m)^(  - at: ).*$`).ReplaceAllString(stdout.String(), `$1"AT"`)
}

// TestManifestsDefault compares the output without a seed, and with seed
// 0, with what the fixed layout printed before -seed was added.
func TestManifestsDefault(t *testing.T) {
	want, err := os.ReadFile("testdata/default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{{"-blocks", "2"}, {"-blocks", "2", "-seed", "0"}} {
		if got := run(t, append(a, args...)...); got != string(want) {
			t.Errorf("%q: output\n%s\nwant testdata/default.yaml", a, got)
		}
	}
}

// TestManifestsSeed checks that each seed names itself, gives the same
// records again and others than any other seed, with none of the fixed
// values, and that every block passes the planner's checks on a kind node.
func TestManifestsSeed(t *testing.T) {
	seen := map[string]uint64{}
	for _, seed := range []uint64{1, 2, 3, 1 << 63} {
		a := append([]string{"-blocks", "8", "-seed", strconv.FormatUint(seed, 10)}, args...)
		out := run(t, a...)
		if again := run(t, a...); again != out {
			t.Errorf("seed %d: two runs differ:\n%s\n%s", seed, out, again)
		}
		docs, ok := strings.CutSuffix(out, fmt.Sprintf("# seed %d\n", seed))
		if !ok {
			t.Errorf("seed %d: output does not end in its seed:\n%s", seed, out)
		}
		if s, ok := seen[docs]; ok {
			t.Errorf("seeds %d and %d give the same records", s, seed)
		}
		seen[docs] = seed
		var placed []endpoint.Placed
		for _, doc := range strings.Split(strings.TrimPrefix(docs, "---\n"), "---\n") {
			var eo v1alpha1.EndpointOwnership
			if err := yaml.UnmarshalStrict([]byte(doc), &eo); err != nil {
				t.Fatal(err)
			}
			node := eo.Spec.Owners[0].NodeName
			facts := endpoint.NodeFacts{NodePort: &endpoint.DefaultNodePortRange, Ephemeral: endpoint.PortRange{First: 32768, Last: 60999},
				UnprivilegedPortStart: 1024, Addresses: []netip.Addr{netip.MustParseAddr(eo.Spec.LocalIP)}}
			for _, e := range eo.Spec.Blocks {
				b, err := endpoint.ParseBlockEntry(eo.Spec, e)
				if err != nil {
					t.Fatal(err)
				}
				p := endpoint.Placed{Node: node, Name: e.Name, Block: b}
				cs := append(endpoint.Collisions(placed, endpoint.NodeHostListeners(node), p), endpoint.HostCollisions(e.Name, b, facts)...)
				if len(cs) > 0 || e.MediaFirst == 20000 || e.GateIngress.Port == 25001 || e.RelayBackend.Port == 26001 || e.KamailioSetID == 1 {
					t.Errorf("seed %d, block %+v: collisions %v; want none and no fixed value", seed, e, cs)
				}
				placed = append(placed, p)
			}
		}
		if len(placed) != 16 {
			t.Errorf("seed %d: %d blocks, want 16", seed, len(placed))
		}
	}
}

func TestManifestsSets(t *testing.T) {
	a := append([]string{"-blocks", "2", "-seed", "7"}, args...)
	docs := func(out string) []string {
		return strings.Split(strings.TrimPrefix(strings.TrimSuffix(out, "# seed 7\n"), "---\n"), "---\n")
	}
	var want []string // the set of each block: name, id, member and revision
	for _, doc := range docs(run(t, a...)) {
		var eo v1alpha1.EndpointOwnership
		if err := yaml.UnmarshalStrict([]byte(doc), &eo); err != nil {
			t.Fatal(err)
		}
		for _, b := range eo.Spec.Blocks {
			want = append(want, fmt.Sprintf("set-%[1]d %[1]d udp:%s:%d 1", b.KamailioSetID, b.GateIngress.BindIP, b.GateIngress.Port))
		}
	}
	var got []string
	for _, doc := range docs(run(t, append([]string{"-sets"}, a...)...)) {
		var sa v1alpha1.SetAuthority
		if err := yaml.UnmarshalStrict([]byte(doc), &sa); err != nil {
			t.Fatal(err)
		}
		if sa.APIVersion != "dra.voip/v1alpha1" || sa.Kind != "SetAuthority" {
			t.Errorf("-sets printed a %s %s, want a dra.voip/v1alpha1 SetAuthority", sa.APIVersion, sa.Kind)
		}
		got = append(got, fmt.Sprintf("%s %d %s %d", sa.Name, sa.Spec.SetID, sa.Spec.Member, sa.Spec.Revision))
	}
	if len(want) != 4 || !slices.Equal(got, want) {
		t.Errorf("-sets printed the sets %q, want those of the 4 blocks, %q", got, want)
	}
}

// TestManifestsMediaPorts checks that -media-ports sets the width of every
// block and leaves the seed's other values as they are without it.
func TestManifestsMediaPorts(t *testing.T) {
	blocks := func(out string) []v1alpha1.BlockEntry {
		t.Helper()
		var all []v1alpha1.BlockEntry
		for _, doc := range strings.Split(strings.TrimPrefix(strings.TrimSuffix(out, "# seed 7\n"), "---\n"), "---\n") {
			var eo v1alpha1.EndpointOwnership
			if err := yaml.UnmarshalStrict([]byte(doc), &eo); err != nil {
				t.Fatal(err)
			}
			for _, e := range eo.Spec.Blocks {
				if _, err := endpoint.ParseBlockEntry(eo.Spec, e); err != nil {
					t.Fatalf("block %+v: %v", e, err)
				}
				all = append(all, e)
			}
		}
		return all
	}
	a := append([]string{"-blocks", "2", "-seed", "7"}, args...)
	drawn, four := blocks(run(t, a...)), blocks(run(t, append([]string{"-media-ports", "4"}, a...)...))
	if len(four) != 4 || len(drawn) != 4 {
		t.Fatalf("%d and %d blocks, want 4", len(four), len(drawn))
	}
	for i, e := range four {
		d := drawn[i]
		if e.MediaLast-e.MediaFirst+1 != 4 || e.GateIngress != d.GateIngress || e.RelayBackend != d.RelayBackend || e.KamailioSetID != d.KamailioSetID {
			t.Errorf("block %d with -media-ports 4: %+v, want 4 media ports and the listeners and set of %+v", i, e, d)
		}
	}
}

// TestManifestsWideBlocks checks that two blocks of 3,072 media ports
// stay below the gate ports.
func TestManifestsWideBlocks(t *testing.T) {
	out := run(t, append([]string{"-blocks", "2", "-seed", "7", "-media-ports", "3072"}, args...)...)
	for _, doc := range strings.Split(strings.TrimPrefix(strings.TrimSuffix(out, "# seed 7\n"), "---\n"), "---\n") {
		var eo v1alpha1.EndpointOwnership
		if err := yaml.UnmarshalStrict([]byte(doc), &eo); err != nil {
			t.Fatal(err)
		}
		for _, e := range eo.Spec.Blocks {
			if e.MediaLast-e.MediaFirst+1 != 3072 || e.MediaLast >= 16384 {
				t.Errorf("block %+v, want 3072 media ports below 16384", e)
			}
		}
	}
}

func TestManifestsUsage(t *testing.T) {
	for _, tc := range []struct {
		args []string
		rc   int
	}{
		{nil, 2},
		{args[:4], 2},
		{append(slices.Clone(args), "extra"), 2},
		{append([]string{"-blocks", "0"}, args...), 2},
		{append([]string{"-blocks", "9"}, args...), 2},
		{append([]string{"-media-ports", "4"}, args...), 2},
		{append([]string{"-seed", "7", "-media-ports", "6"}, args...), 2},
		{append([]string{"-seed", "7", "-media-ports", "3076"}, args...), 2},
		{append([]string{"-blocks", "6", "-seed", "7", "-media-ports", "3072"}, args...), 1},
		{append([]string{"-seed", "7", "-media-ports", "-4"}, args...), 2},
		{append(slices.Clone(args[:2]), append([]string{"-ip", "10.89.0.3"}, args[4:]...)...), 2},
		{append(slices.Clone(args[:2]), append([]string{"-ip", "10.89.0.3,127.0.0.1"}, args[4:]...)...), 1},
	} {
		var stdout, stderr bytes.Buffer
		if rc := cli(tc.args, &stdout, &stderr); rc != tc.rc || stdout.Len() != 0 {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", tc.args, rc, stdout.String(), stderr.String())
		}
	}
}
