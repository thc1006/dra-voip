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

package g2

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// g2Up runs g2_up 2 after the shell assignments vars, with args added to
// the chart's and the cluster and its tools as fakes. The directory it
// returns has chart-args, calls, the cluster_up, manifests and add_relay
// calls one per line, and relays, the relays g2_up waits for.
func g2Up(t *testing.T, vars string, args ...string) string {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fake, out := t.TempDir(), t.TempDir()
	for name, b := range map[string]string{
		"hack/kind/cluster.sh":                       "#!/bin/sh\n[ $3 != faults-of-r:1 ] || { echo f@sha256:4; exit; }\necho e@sha256:1; echo k@sha256:2; echo p@sha256:3\n",
		"test/e2e/g2/gatefault-image.sh":             "#!/bin/sh\necho faults-of-$1\n",
		"_output/images/voip-relay.json":             `{"image": "r:1"}`,
		"_output/images/voip-kamailio-executor.json": `{"image": "localhost/dra-voip/voip-kamailio-executor:c0ffee"}`,
		"deployments/helm/dra-voip/values.yaml":      "images:\n  kamailio: k:1@sha256:2\n  postgres: p:1@sha256:3\n",
	} {
		name = filepath.Join(fake, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(b), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := `source "$1/test/e2e/g2/lib.sh" "$3"
# cluster_up sets subnet on kind.
root=$2 runtime=true kubectl=(true) subnet=10.89.0.0/24 worker=w1 worker2=w2
for f in built step blocks wait_for refused_psql; do eval "$f() { :; }"; done
path() { echo "path $*" >>"$out/path-calls"; }
for f in cluster_up manifests add_relay; do eval "$f() { echo \"$f \$* \${media_ports:+media_ports=\$media_ports}\" >>\"\$out/calls\"; }"; done
claim() { echo '{}'; }
install_chart() { printf '%s\n' "$@" >"$out/chart-args"; }
` + vars + `
g2_up 2 "${@:4}"
printf '%s\n' "${relays[@]}" >"$out/relays"`
	cmd := exec.Command("bash", append([]string{"-c", script, "g2up", repo, fake, out}, args...)...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("g2_up: %v\n%s", err, b)
	}
	return out
}

// g2_up adds the arguments after UAS to the chart's, as M17's kind
// driver adds relay.startDeadlineSeconds=0.
func TestG2UpHelmArgs(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(g2Up(t, "", "--set", "relay.startDeadlineSeconds=0"), "chart-args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(b)), "\n")
	if n := len(args); n < 4 || args[0] != "--set" || args[1] != "witness.source=kamailio" || args[n-2] != "--set" || args[n-1] != "relay.startDeadlineSeconds=0" {
		t.Errorf("the chart got %q, want G2's values and then relay.startDeadlineSeconds=0", args)
	}
}

// With g2_relay_faults the chart's relays run the faults image built from
// the release one, by its digest in the cluster.
func TestG2UpRelayFaults(t *testing.T) {
	for vars, want := range map[string]bool{"": false, "g2_relay_faults=1": true, "g2_relay_faults=1 g2_kamailio_node=w1": true} {
		b, err := os.ReadFile(filepath.Join(g2Up(t, vars), "chart-args"))
		if err != nil || strings.Contains(string(b), "--set\nrelay.image=f@sha256:4\n") != want {
			t.Errorf("after %q the chart got\n%s\n%v; want the faults image %t", vars, b, err, want)
		}
	}
}

// g2_up gives each worker g2_blocks blocks, 2 unless set, and starts
// relay-2 on worker-b unless g2_relays is 1, as M04 asks; g2_media_ports
// reaches both inventories as media_ports.
func TestG2UpOptions(t *testing.T) {
	both := []string{"voip-ns1 relay-1", "voip-ns2 relay-2"}
	for _, tc := range []struct {
		vars          string
		calls, relays []string
	}{
		{"", []string{"cluster_up 2", "manifests 2 -sets", "add_relay voip-ns1 relay-1 w1", "add_relay voip-ns2 relay-2 w2"}, both},
		{"g2_blocks=1 g2_relays=1", []string{"cluster_up 1", "manifests 1 -sets", "add_relay voip-ns1 relay-1 w1"}, both[:1]},
		{"g2_media_ports=256", []string{"cluster_up 2 media_ports=256", "manifests 2 -sets media_ports=256",
			"add_relay voip-ns1 relay-1 w1 media_ports=256", "add_relay voip-ns2 relay-2 w2 media_ports=256"}, both},
	} {
		out := g2Up(t, tc.vars)
		for f, want := range map[string][]string{"calls": tc.calls, "relays": tc.relays} {
			b, err := os.ReadFile(filepath.Join(out, f))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for l := range strings.Lines(string(b)) {
				got = append(got, strings.TrimSpace(l))
			}
			if !slices.Equal(got, want) {
				t.Errorf("g2_up after %q: %s %q, want %q", tc.vars, f, got, want)
			}
		}
	}
}

// With g2_kamailio_node Kamailio runs on that worker and listens on its
// address, relay-1 runs on the other worker, and relay-2 beside Kamailio.
func TestG2UpKamailioNode(t *testing.T) {
	const address = `runtime=address; address() { echo "address-of-${*: -1}"; }; `
	for node, want := range map[string][2]string{"": {"w1", "w2"}, "w1": {"w2", "w1"}, "w2": {"w1", "w2"}} {
		out := g2Up(t, address+"g2_kamailio_node="+node)
		args, err := os.ReadFile(filepath.Join(out, "chart-args"))
		if err != nil {
			t.Fatal(err)
		}
		calls, err := os.ReadFile(filepath.Join(out, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		for i, relay := range []string{"voip-ns1 relay-1 ", "voip-ns2 relay-2 "} {
			if !strings.Contains(string(calls), "add_relay "+relay+want[i]+" ") {
				t.Errorf("Kamailio on %q: %s, want %son %s", node, calls, relay, want[i])
			}
		}
		selects := strings.Contains(string(args), `kamailio.nodeSelector.kubernetes\.io/hostname=`+node+"\n") &&
			strings.Contains(string(args), `kamailio.nodeSelector.node-role\.kubernetes\.io/control-plane=null`+"\n")
		if selects != (node != "") || node != "" && !strings.Contains(string(args), "kamailio.listen=address-of-"+node+":5060\n") {
			t.Errorf("Kamailio on %q: the chart got\n%s", node, args)
		}
	}
}

// A g2_kamailio_node that is no node of the cluster stops g2_up before it
// makes the cluster.
func TestG2UpUnknownKamailioNode(t *testing.T) {
	for _, node := range []string{"w3", "w", "w1 w2"} {
		out := g2Up(t, `name=c; fail() { echo "fail $*" >>"$out/calls"; exit 0; }; g2_kamailio_node='`+node+`'`)
		b, err := os.ReadFile(filepath.Join(out, "calls"))
		if err != nil {
			t.Fatal(err)
		}
		if want := "fail g2_kamailio_node " + node + " is not one of c-control-plane, w1 and w2\n"; string(b) != want {
			t.Errorf("g2_up called %q, want %q", b, want)
		}
	}
}

// demo.sh's manifests fixes the blocks' width with media_ports and
// otherwise leaves the width to the seed.
func TestManifestsMediaPorts(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for vars, want := range map[string]string{"": "-sets\n", "media_ports=256": "-sets -media-ports=256\n"} {
		script := `source "$1/test/e2e/g2/lib.sh" "$2"
go() { echo "$*"; }
root=$2 worker=a worker2=b ips=(i j) uuids=(u v) DEMO_SEED=7 ` + vars + `
manifests 1 -sets`
		b, err := exec.Command("bash", "-c", script, "manifests", repo, t.TempDir()).CombinedOutput()
		if err != nil || !strings.HasSuffix(string(b), want) {
			t.Errorf("manifests after %q ran %q (%v), want it to end in %q", vars, b, err, want)
		}
	}
}

// other_journals keeps the journal of each relay but the drained one,
// from the node of its RelayEpoch.
func TestOtherJournals(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/lib.sh" "$2"
relays=("ns1 relay-1" "ns2 relay-2" "ns3 relay-3")
claim() { echo "{\"metadata\": {\"uid\": \"uid-$2\"}}"; }
relay_epoch() { echo "{\"spec\": {\"node\": \"node-of-$1\"}}"; }
fake_exec() { echo "$2 $4"; }
runtime=fake_exec
other_journals relay-2`
	if b, err := exec.Command("bash", "-c", script, "journals", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("other_journals: %v\n%s", err, b)
	}
	for p, want := range map[string]string{
		"relay-1": "node-of-uid-relay-1 /var/lib/dra-voip/journal/uid-relay-1/ng.journal\n",
		"relay-3": "node-of-uid-relay-3 /var/lib/dra-voip/journal/uid-relay-3/ng.journal\n",
	} {
		if b, err := os.ReadFile(filepath.Join(out, "ng-"+p+".journal")); err != nil || string(b) != want {
			t.Errorf("ng-%s.journal = %q, %v; want %q", p, b, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "ng-relay-2.journal")); err == nil {
		t.Error("other_journals kept the drained relay's journal")
	}
}

func TestFreshNeighbors(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := os.Mkdir(filepath.Join(out, "summary"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := `source "$1/test/e2e/g2/lib.sh" "$2"
name=c worker=w1 worker2=w2 subnet=10.89.0.0/24
fake_exec() { echo "${*:2}" >>"$out/calls"; [[ $5 != show ]] || echo "neighbors of $2"; }
runtime=fake_exec
fresh_neighbors call-b1 223 224`
	if b, err := exec.Command("bash", "-c", script, "neighbors", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("fresh_neighbors: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "calls"))
	var want strings.Builder
	for _, n := range []string{"c-control-plane", "w1", "w2"} {
		want.WriteString(n + " ip neigh show\n" + n + " ip neigh flush to 10.89.0.223\n" + n + " ip neigh flush to 10.89.0.224\n")
		if s, err := os.ReadFile(filepath.Join(out, "summary", "neigh-"+n+"-call-b1.txt")); err != nil || string(s) != "neighbors of "+n+"\n" {
			t.Errorf("neigh-%s-call-b1.txt = %q, %v", n, s, err)
		}
	}
	if err != nil || string(b) != want.String() {
		t.Errorf("runtime calls = %q, %v; want %q", b, err, want.String())
	}
}

// g2_up passes each word of g2_extra_uas to path ualist as -extra, and
// none unless set.
func TestG2UpExtraUAs(t *testing.T) {
	for _, tc := range []struct{ vars, want string }{
		{"", "path ualist -subnet 10.89.0.0/24 -kamailio  -uas 2\n"},
		{`g2_extra_uas="225:5060 226:5070"`, "path ualist -subnet 10.89.0.0/24 -kamailio  -uas 2 -extra 225:5060 -extra 226:5070\n"},
	} {
		b, err := os.ReadFile(filepath.Join(g2Up(t, tc.vars), "path-calls"))
		if err != nil || string(b) != tc.want {
			t.Errorf("g2_up after %q called %q, %v; want %q", tc.vars, b, err, tc.want)
		}
	}
}

// With a seed, g2_up records the run under its script's name before the
// UAs, which come after the cluster; without one it records none.
func TestG2UpRunJSON(t *testing.T) {
	for vars, want := range map[string]string{"": "", "DEMO_SEED=0": "", "DEMO_SEED=7": "path run-json -case g2up -seed 7 -commit c0ffee @out\npath ualist "} {
		out := g2Up(t, "head=c0ffee "+vars)
		b, err := os.ReadFile(filepath.Join(out, "path-calls"))
		if got := strings.ReplaceAll(string(b), out, "@out"); err != nil || !strings.HasPrefix(got, want) || strings.Contains(got, "run-json") != (want != "") {
			t.Errorf("g2_up after %q called %q, %v; want %q first", vars, got, err, want)
		}
	}
}

// g2_up removes the run.json of an earlier run before it makes the cluster,
// so that a run which stops there does not leave it.
func TestG2UpOldRunJSON(t *testing.T) {
	out := g2Up(t, `mkdir "$out/record"; echo old >"$out/record/run.json"
cluster_up() { ls "$out/record" >"$out/left"; }`)
	if b, err := os.ReadFile(filepath.Join(out, "left")); err != nil || len(b) > 0 {
		t.Errorf("record holds %q, %v, when the cluster is made; want nothing", b, err)
	}
}

// journal keeps a journal's zero blocks as holes, gives it its name once
// it is whole, and keeps nothing of a read that fails, nor the file of an
// earlier run.
func TestJournal(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "ng-relay-2.journal"), []byte("earlier"), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `set -o pipefail
source "$1/test/e2e/g2/lib.sh" "$2"
fake_exec() { echo "$2"; head -c 1M /dev/zero; [[ $2 != bad && ! -e $out/ng.journal ]]; }
runtime=fake_exec
journal good u1 ng.journal
if journal bad u2 ng-relay-2.journal; then echo "the failed read succeeded"; fi`
	if b, err := exec.Command("bash", "-c", script, "journal", repo, out).CombinedOutput(); err != nil || len(b) > 0 {
		t.Fatalf("journal: %v\n%s", err, b)
	}
	name := filepath.Join(out, "ng.journal")
	b, err := os.ReadFile(name)
	if want := append([]byte("good\n"), make([]byte, 1<<20)...); err != nil || !bytes.Equal(b, want) {
		t.Errorf("ng.journal: %d bytes, %v; want %d", len(b), err, len(want))
	}
	if n := diskSpace(t, name); n >= 1<<20 {
		t.Errorf("ng.journal takes %d bytes, want its zeros as holes", n)
	}
	if left, _ := filepath.Glob(filepath.Join(out, "ng-relay-2.journal*")); len(left) > 0 {
		t.Errorf("a failed read left %q", left)
	}
}

// freed looks at the last drain of a block, not at an earlier relay's.
func TestFreed(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := `set -o pipefail
source "$1/test/e2e/g2/lib.sh" "$2"
fake() {
  [[ $1 != get ]] || { echo pod/node; return; }
  for m in $moves; do
    echo "dravoip-event {\"kind\":\"block-state\",\"data\":{\"block\":\"b0\",\"from\":\"${m%-*}\",\"to\":\"${m#*-}\"}}"
  done
}
kubectl=(fake) moves=$3
freed node-1 b0 >/dev/null`
	const once = "Serving-Draining Draining-Cleaning Cleaning-Cooling Cooling-Available"
	for moves, want := range map[string]bool{
		"Serving-Draining":         false,
		once:                       true,
		once + " Serving-Draining": false,
		once + " " + once:          true,
	} {
		b, err := exec.Command("bash", "-c", script, "freed", repo, t.TempDir(), moves).CombinedOutput()
		if (err == nil) != want {
			t.Errorf("freed after %q: %v, want %v; output %s", moves, err, want, b)
		}
	}
}

// diskSpace is the space file name takes on its file system.
func diskSpace(t *testing.T, name string) int64 {
	t.Helper()
	fi, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Blocks * 512
}
