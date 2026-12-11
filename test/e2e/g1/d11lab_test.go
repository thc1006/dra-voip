//go:build e2e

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

package g1

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d11Variants are D11-G1's variants.
var d11Variants = []string{"starting", "prepared", "register-early"}

// TestD11 runs D11-G1's variants on the lab in the order the seed draws,
// each with hack/lab/d11.sh on the lab host LAB_HOST (ssh config
// LAB_SSH_CONFIG, as hack/lab/lab.sh takes them) from the stage directory
// STAGE there, and writes the attempt's summary. A formal run first
// checks the stage's image records, stageImages, against HEAD.
//
//	LAB_HOST=host go test ./test/e2e/g1 -tags e2e -count=1 -timeout 120m -run TestD11 -args -env=lab -evidence=DIR -stage=STAGE -purpose=formal
func TestD11(t *testing.T) {
	host := os.Getenv("LAB_HOST")
	if *env != "lab" || *evidence == "" || *stage == "" || host == "" {
		t.Fatalf("needs -env=lab, -evidence, -stage and LAB_HOST, not %q, %q, %q and %q", *env, *evidence, *stage, host)
	}
	if *purpose != "formal" && *purpose != "check" {
		t.Fatalf("-purpose is %q, want formal or check", *purpose)
	}
	dir := filepath.Join(*evidence, "D11-G1")
	if *purpose == "formal" {
		formalImages(t, host, dir)
	}
	a, s := plan(t, dir, "D11-G1", d11Variants)
	r0, err := D11Run(runjson.Purpose(*purpose), a, "", s)
	if err != nil {
		t.Fatal(err)
	}
	a.Role, a.Purpose, a.Environment = r0.Role, r0.Purpose, r0.Environment
	var runs []string
	for _, v := range a.Variants {
		t.Run(v, func(t *testing.T) {
			r, err := D11Run(runjson.Purpose(*purpose), a, v, s)
			if err != nil {
				t.Fatal(err)
			}
			vr := d11(t, host, filepath.Join(dir, v), r)
			t.Logf("%s: %s %q", v, vr.Verdict.Value, vr.Verdict.Reasons)
		})
		if _, err := os.Stat(filepath.Join(dir, v, "run.json")); err == nil {
			runs = append(runs, filepath.Join(v, "run.json"))
		}
	}
	sum, err := WriteSummary(dir, a, runs)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("D11-G1 series %d attempt %d: %s %q", a.Series, a.Attempt, sum.Verdict, sum.Reasons)
}

// formalImages refuses a formal run unless the tree is clean and the
// images in the stage were built from HEAD, and keeps the stage's records
// of them in dir/images.
func formalImages(t *testing.T, host, dir string) {
	if _, err := command(".", "git", "diff", "--quiet", "HEAD"); err != nil {
		t.Fatal("a formal run's images are built from HEAD; commit or stash the changes first")
	}
	head, err := command(".", "git", "rev-parse", "HEAD")
	if err == nil {
		err = os.MkdirAll(filepath.Join(dir, "images"), 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	records := map[string][]byte{}
	for _, name := range stageImages {
		b, err := command(".", "ssh", append(sshArgs(host), "--", "cat", path.Join(*stage, name))...)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "images", name), b, 0o644)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		records[name] = b
	}
	if err := FormalImages(records, strings.TrimSpace(string(head))); err != nil {
		t.Fatal(err)
	}
}

// sshArgs are ssh's arguments for host, with LAB_SSH_CONFIG if set.
func sshArgs(host string) []string {
	if c := os.Getenv("LAB_SSH_CONFIG"); c != "" {
		return []string{"-F", c, host}
	}
	return []string{host}
}

var (
	stage   = flag.String("stage", "", "D11-G1's stage directory on the lab host")
	purpose = flag.String("purpose", "check", "D11-G1's purpose: formal or check")
)

// d11 runs variant r.Variant with d11.sh on host, copies what it
// collected to dir/raw and judges it.
func d11(t *testing.T, host, dir string, r0 runjson.Run) VariantRun {
	r := VariantRun{Run: r0}
	r.RunID, r.Start = runjson.RunID(g0a.NewRunID()), time.Now().UTC()
	head, err := command(".", "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r.Commits.Test = runjson.Commit(strings.TrimSpace(string(head)))
	r.Commits.Analyzer = r.Commits.Test
	ssh := sshArgs(host)
	out := path.Join("dra-voip-d11", "runs", string(r.RunID))
	log, err := command(".", "ssh", append(ssh, "--", path.Join(*stage, "d11.sh"), string(r.Variant), *stage, out)...)
	if err := errors.Join(err, os.MkdirAll(filepath.Join(dir, "raw"), 0o755), os.WriteFile(filepath.Join(dir, "d11.log"), log, 0o644)); err != nil {
		t.Fatal(err)
	}
	pull := append([]string{"-c", `ssh "$@" | tar -x -C "$0"`, filepath.Join(dir, "raw")}, append(ssh, "--", "tar", "-C", out, "-cf", "-", ".")...)
	if _, err := command(".", "sh", pull...); err != nil {
		t.Fatal(err)
	}
	r.Observations = judgeD11(t, &r, dir)
	recordLab(t, &r, dir)
	r.End = time.Now().UTC()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// recordLab sets r's lab block and lab commit from the lab host's state
// that d11.sh saved in dir/raw/lab, and lists the files the block names.
func recordLab(t *testing.T, r *VariantRun, dir string) {
	var steps [2]LabState
	for i, step := range []string{"before", "after"} {
		s, err := ReadLabState(func(name string) ([]byte, error) {
			return os.ReadFile(filepath.Join(dir, "raw", "lab", step, name))
		})
		if err != nil {
			t.Errorf("lab state %s: %v", step, err)
			return
		}
		b, err := json.MarshalIndent(s.Bridge, "", "  ")
		if err == nil {
			err = r.Save(dir, runjson.ID("bridge-netfilter-"+step), "bridge-netfilter", "lab/"+step+"/bridge-netfilter.json", append(b, '\n'))
		}
		// The qdiscs show that no netem was applied.
		if q, qerr := os.ReadFile(filepath.Join(dir, "raw", "lab", step, "qdiscs.txt")); err == nil {
			err = errors.Join(qerr, r.Save(dir, runjson.ID("qdiscs-"+step), "harness-log", "raw/lab/"+step+"/qdiscs.txt", q))
		}
		if err != nil {
			t.Fatal(err)
		}
		steps[i] = s
	}
	b, err := os.ReadFile(filepath.Join(dir, "raw", "lab", "before", "nft-ruleset.txt"))
	if err == nil {
		err = r.Save(dir, "nft-ruleset", "nft-ruleset", "raw/lab/before/nft-ruleset.txt", b)
	}
	if err != nil {
		t.Fatal(err)
	}
	r.Lab, r.Commits.Lab = D11Lab(steps[0], steps[1]), steps[0].Commit
}

// judgeD11 reads what d11.sh collected in dir/raw, lists it in r's files,
// judges it and sets r's verdict.
func judgeD11(t *testing.T, r *VariantRun, dir string) []Observation {
	read := func(id runjson.ID, kind runjson.FileKind, name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, "raw", name))
		if err != nil {
			t.Logf("%s: %v", name, err)
			return nil
		}
		if err := r.Save(dir, id, kind, path.Join("raw", name), b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	fileID := func(name string) runjson.ID { return runjson.ID(strings.NewReplacer("/", "-", ".", "-").Replace(name)) }
	field := func(kind runjson.FileKind, name string, i int) string {
		f := strings.Fields(string(read(fileID(name), kind, name)))
		if len(f) <= i {
			return ""
		}
		return f[i]
	}
	record := func(id runjson.ID, kind runjson.FileKind, name string) []events.Event {
		r, err := ReadEvents(bytes.NewReader(read(id, kind, name)))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// stateDB returns the path of the copy of state.db that d11.sh took
	// as name.db, or "" when the one it took right after differs: a write
	// of dra-voip-node may have fallen into either.
	stateDB := func(name string) string {
		b := read(fileID(name+".db"), "state-db", name+".db")
		if len(b) == 0 || !bytes.Equal(b, read(fileID(name+"-again.db"), "state-db", name+"-again.db")) {
			t.Logf("%s.db: none, or not the same as the copy after it", name)
			return ""
		}
		return filepath.Join(dir, "raw", name+".db")
	}
	x := Reset{UID: field("harness-log", "relay-1.txt", 1), Files: sums(read("files-before", "cdi-spec", "before/files.txt")),
		Boots:     [2]string{field("kernel-state", "before/boot-id.txt", 0), field("kernel-state", "after/boot-id.txt", 0)},
		NodeBoots: [2]string{field("harness-log", "before/node-boot-id.txt", 0), field("harness-log", "after/node-boot-id.txt", 0)},
		Node: append(record("dra-voip-node-previous", "component-log", "after/dra-voip-node-previous.log"),
			record("dra-voip-node-after", "component-log", "after/dra-voip-node.log")...),
		Observer:  record("observer-readings", "observer-readings", "after/observer.txt"),
		Journal:   string(read("journal-after", "component-log", "after/journal.txt")),
		Container: field("harness-log", "after/container-endpoint-sha256.txt", 0)}
	n, err := strconv.Atoi(field("harness-log", "before/relay-1-containers.txt", 0))
	if err != nil {
		n = -1
	}
	x.Containers = n
	for i, step := range []string{"before", "after"} {
		x.Checkpoint[i] = checkpointCDI(read(runjson.ID("kubelet-checkpoint-"+step), "kubelet-checkpoint", step+"/checkpoint.json"), x.UID)
		x.Claims[i] = allocated(t, read(runjson.ID("claims-"+step), "api-snapshot", step+"/claims.json"))
	}
	read("timeline", "timeline", "steps.txt")
	reset := runjson.Injection{ID: "vm-reset", Kind: "vm-reset", Observer: "lab-host", Host: "worker-a", Clock: "CLOCK_REALTIME",
		Observed: x.Boots[1] != "" && x.Boots[0] != x.Boots[1]}
	r.Injections = append(r.Injections, reset)
	obs := []Observation{RebuildBeforeRegister(x), SameCDI(x, r.Variant != "starting"), NoNewAllocation(x), BootChanged(x)}
	if r.Variant == "register-early" {
		hit := strings.Contains(string(read("fault-hits", "fault-hits", "after/fault-hits.log")), "start/register-early")
		r.Injections = append(r.Injections, runjson.Injection{ID: "fault-point", Kind: "fault-point", Observer: "worker-a",
			Host: "worker-a", Clock: "CLOCK_REALTIME", Rule: "start/register-early reorder", Observed: hit})
		r.Observations = obs
		r.JudgeRegisterEarly(hit)
		return obs
	}
	rclaim := field("harness-log", "relay-r.txt", 1)
	spec, config, checked := nodeFiles(read("relay-r-files", "harness-log", "after/relay-r-files.txt"))
	replay := Replay{UID: rclaim, Revoked: revoked(t, stateDB("before/state"), rclaim),
		Reply: read("prepare-relay-r", "harness-log", "after/prepare-relay-r.json"), Spec: spec, Config: config}
	held, ok := holder(t, stateDB("after/state-relay-r"), rclaim)
	replay.Holder, replay.Checked = held != "", checked && ok
	obs = append(obs, RevokedReplayRejected(replay))
	if r.Variant == "starting" {
		var claim resourceapi.ResourceClaim
		_ = json.Unmarshal(read("c6-claim", "api-snapshot", "after/c6-claim.json"), &claim)
		f := Forcing{UID: string(claim.UID), Block: x.Claims[0][x.UID], Written: device(claim),
			Results: PreparedAgain(inBoot(x.Node, x.Boots[1]), string(claim.UID), 0)}
		f.Spec, f.Config, checked = nodeFiles(read("c6-files", "harness-log", "after/c6-files.txt"))
		db := stateDB("after/state-c6")
		held, ok := holder(t, db, f.UID)
		f.Holder, f.Checked = held != "", checked && ok
		f.State = storedBlockState(t, db, path.Base(f.Block))
		obs = append(obs, QuarantinedRejected(f))
	}
	r.Observations = obs
	r.JudgeD11()
	return obs
}

func TestJudgeD11StateDB(t *testing.T) {
	src, uid := t.TempDir(), "b9cec4c4-0000-4000-8000-000000000001"
	if err := state.CreateDB(src, "4c4c4544-0000-1010-8000-b3c04f4b4b32"); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(src, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	err = state.Update(db, func(tx *state.LocalTx) error {
		_, err := tx.AddClaim(state.Revoked, uid, state.ClaimEntry{Time: 1, Source: state.SourceUnprepare})
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(src, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	copies := []string{"before/state", "after/state-relay-r", "after/state-c6"}
	// read reports whether the observation of kind has no reason with text.
	read := func(obs []Observation, kind, text string) bool {
		i := slices.IndexFunc(obs, func(o Observation) bool { return o.Kind == kind })
		return !slices.ContainsFunc(obs[i].Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), text) })
	}
	for _, tc := range []struct {
		differs string
		want    [3]bool
	}{
		{"", [3]bool{true, true, true}},
		{"before/state", [3]bool{false, true, true}},
		{"after/state-relay-r", [3]bool{true, false, true}},
		{"after/state-c6", [3]bool{true, true, false}},
	} {
		dir := t.TempDir()
		raw := map[string][]byte{"relay-r.txt": []byte("relay-r-claim " + uid + "\n"),
			"after/relay-r-files.txt": []byte("checked\n"), "after/c6-files.txt": []byte("checked\n")}
		for _, c := range copies {
			raw[c+".db"], raw[c+"-again.db"] = b, b
		}
		if tc.differs != "" {
			raw[tc.differs+"-again.db"] = append(slices.Clone(b), 0)
		}
		for name, data := range raw {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, data, 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: "starting"}}
		obs := judgeD11(t, &r, dir)
		sum := runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(b)))
		for _, c := range copies {
			if !slices.ContainsFunc(r.Files, func(f runjson.File) bool {
				return f.Path == runjson.RelPath("raw/"+c+".db") && f.Kind == "state-db" && f.SHA256 == sum
			}) {
				t.Errorf("%q differs: no raw/%s.db of kind state-db and SHA-256 %s in %+v", tc.differs, c, sum, r.Files)
			}
		}
		got := [3]bool{read(obs, "d11-revoked-replay-rejected", "revocation"), read(obs, "d11-revoked-replay-rejected", "were not read"),
			read(obs, "d11-quarantined-new-uid-rejected", "were not read")}
		if got != tc.want {
			t.Errorf("%q differs: revocation, relay-r's and C6's state.db read %v, want %v", tc.differs, got, tc.want)
		}
	}
}

// d11Record is worker-a's record, as hack/demo/manifests names it.
const d11Record = "demo.10.78.0.11"

// sums returns the SHA-256 by path in the output of sha256sum.
func sums(b []byte) map[string]string {
	out := map[string]string{}
	for l := range strings.Lines(string(b)) {
		if sum, p, ok := strings.Cut(strings.TrimSpace(l), "  "); ok {
			out[p] = sum
		}
	}
	return out
}

// allocated returns each claim's UID in the ResourceClaimList b with the
// pool and device it is allocated, "" for none.
func allocated(t *testing.T, b []byte) map[string]string {
	var list resourceapi.ResourceClaimList
	if err := json.Unmarshal(b, &list); err != nil {
		t.Logf("claims: %v", err)
		return nil
	}
	out := map[string]string{}
	for _, c := range list.Items {
		out[string(c.UID)] = device(c)
	}
	return out
}

// nodeFiles reads d11.sh's lines "spec" and "config": a claim's CDI spec
// and config directory were on worker-a, and "checked": the probe ran.
func nodeFiles(b []byte) (spec, config, checked bool) {
	f := strings.Fields(string(b))
	return slices.Contains(f, "spec"), slices.Contains(f, "config"), slices.Contains(f, "checked")
}

// viewD11 runs f on worker-a's record in the copy of state.db at db, ""
// for none, and reports whether it could.
func viewD11(t *testing.T, db string, f func(*state.LocalTx) error) bool {
	if db == "" {
		return false
	}
	d, err := bolt.Open(db, 0o600, &bolt.Options{ReadOnly: true, Timeout: time.Second})
	if err != nil {
		t.Logf("%s: %v", db, err)
		return false
	}
	if err := errors.Join(state.View(d, f), d.Close()); err != nil {
		t.Logf("%s: %v", db, err)
		return false
	}
	return true
}

// revoked reports whether state.db at db holds uid's revocation.
func revoked(t *testing.T, db, uid string) bool {
	var ok bool
	viewD11(t, db, func(tx *state.LocalTx) (err error) {
		_, ok, err = tx.Claim(state.Revoked, uid)
		return err
	})
	return ok
}

// holder returns the block of worker-a's record that uid holds, if any,
// and whether state.db at db could be read.
func holder(t *testing.T, db, uid string) (string, bool) {
	var held string
	ok := viewD11(t, db, func(tx *state.LocalTx) error {
		blocks, err := tx.Blocks(d11Record)
		for _, b := range blocks {
			if b.ClaimUID == uid {
				held = b.Name
			}
		}
		return err
	})
	return held, ok
}

// storedBlockState returns the state of worker-a's block in state.db at db.
func storedBlockState(t *testing.T, db, block string) string {
	var s string
	viewD11(t, db, func(tx *state.LocalTx) error {
		b, _, err := tx.Block(d11Record, block)
		s = b.State
		return err
	})
	return s
}
