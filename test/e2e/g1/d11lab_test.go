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
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d11Variants are D11-G1's variants.
var d11Variants = []string{"starting", "prepared", "register-early"}

// TestD11 runs D11-G1's variants on the lab.
//
//	LAB_HOST=host go test ./test/e2e/g1 -tags e2e -count=1 -timeout 120m -run TestD11 -args -env=lab -evidence=DIR -stage=STAGE -purpose=formal
func TestD11(t *testing.T) { labCase(t, "D11-G1", d11Variants, judgeD11) }

// labCase runs the variants of caseID on the lab in the order the seed
// draws, each with hack/lab/d11.sh on the lab host LAB_HOST (ssh config
// LAB_SSH_CONFIG, as hack/lab/lab.sh takes them) from the stage directory
// STAGE there, judges each with judge, writes the attempt's summary and
// fails t unless it is PASS. A formal run first checks the stage's image
// records, StageImages, against HEAD.
func labCase(t *testing.T, caseID string, variants []string, judge func(*testing.T, *VariantRun, string) []Observation) {
	host := os.Getenv("LAB_HOST")
	if *env != "lab" || *evidence == "" || *stage == "" || host == "" {
		t.Fatalf("needs -env=lab, -evidence, -stage and LAB_HOST, not %q, %q, %q and %q", *env, *evidence, *stage, host)
	}
	if *purpose != "formal" && *purpose != "check" {
		t.Fatalf("-purpose is %q, want formal or check", *purpose)
	}
	dir := filepath.Join(*evidence, caseID)
	if *purpose == "formal" {
		formalImages(t, host, dir)
	}
	a, s := plan(t, dir, caseID, variants)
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
			vr := d11(t, host, filepath.Join(dir, v), r, judge)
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
	if err := sum.failure(); err != nil {
		t.Error(err)
	}
	t.Logf("%s series %d attempt %d: %s %q", caseID, a.Series, a.Attempt, sum.Verdict, sum.Reasons)
}

// formalImages refuses a formal run unless the tree is clean and the
// images in the stage were built from HEAD, and keeps the stage's records
// of them in dir/images.
func formalImages(t *testing.T, host, dir string) {
	head, err := CleanHead(".")
	if err == nil {
		err = os.MkdirAll(filepath.Join(dir, "images"), 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	records := map[string][]byte{}
	for _, name := range StageImages {
		b, err := kind.Command(".", "ssh", append(sshArgs(host), "--", "cat", path.Join(*stage, name))...)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "images", name), b, 0o644)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		records[name] = b
	}
	if err := FormalImages(records, head, StageImages); err != nil {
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

var stage = flag.String("stage", "", "the stage directory of d11.sh on the lab host")

// d11 runs variant r.Variant with d11.sh on host, copies what it
// collected to dir/raw and judges it with judge.
func d11(t *testing.T, host, dir string, r0 runjson.Run, judge func(*testing.T, *VariantRun, string) []Observation) VariantRun {
	r := VariantRun{Run: r0}
	r.RunID, r.Start = runjson.RunID(lab.NewRunID()), time.Now().UTC()
	head, err := kind.Command(".", "git", "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	r.Commits.Test = runjson.Commit(strings.TrimSpace(string(head)))
	r.Commits.Analyzer = r.Commits.Test
	ssh := sshArgs(host)
	out := path.Join("dra-voip-d11", "runs", string(r.RunID))
	log, err := kind.Command(".", "ssh", append(ssh, "--", "env", "LAB_PURPOSE="+string(r.Purpose), path.Join(*stage, "d11.sh"), string(r.Variant), *stage, out)...)
	if err := errors.Join(err, os.MkdirAll(filepath.Join(dir, "raw"), 0o755), os.WriteFile(filepath.Join(dir, "d11.log"), log, 0o644)); err != nil {
		t.Fatal(err)
	}
	pull := append([]string{"-c", `ssh "$@" | tar -x -C "$0"`, filepath.Join(dir, "raw")}, append(ssh, "--", "tar", "-C", out, "-cf", "-", ".")...)
	if _, err := kind.Command(".", "sh", pull...); err != nil {
		t.Fatal(err)
	}
	r.Observations = judge(t, &r, dir)
	if err := errors.Join(RecordLab(&r, dir), RecordRanOn(&r, dir)); err != nil {
		r.NotRecorded(err)
	}
	r.End = time.Now().UTC()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// judgeD11 reads what d11.sh collected in dir/raw, lists it in r's files,
// judges it and sets r's verdict.
func judgeD11(t *testing.T, r *VariantRun, dir string) []Observation {
	raw := labRaw{t, r, dir}
	read, field, record, stateDB := raw.read, raw.field, raw.record, raw.stateDB
	uid := field("harness-log", "relay-1.txt", 1)
	x := Reset{UID: uid, Files: claimSums(read("files-before", "cdi-spec", "before/files.txt"), uid),
		Boots:     [2]string{field("kernel-state", "before/boot-id.txt", 0), field("kernel-state", "after/boot-id.txt", 0)},
		NodeBoots: [2]string{field("harness-log", "before/node-boot-id.txt", 0), field("harness-log", "after/node-boot-id.txt", 0)},
		Node: append(record("dra-voip-node-previous", "component-log", "after/dra-voip-node-previous.log"),
			record("dra-voip-node-after", "component-log", "after/dra-voip-node.log")...),
		Observer:  record("observer-readings", "observer-readings", "after/observer.txt"),
		Journal:   string(read("journal-after", "component-log", "after/journal.txt")),
		Container: containerSum(field("harness-log", "after/container-endpoint-sha256.txt", 0))}
	n, err := strconv.Atoi(field("harness-log", "before/relay-1-containers.txt", 0))
	if err != nil {
		n = -1
	}
	x.Containers = n
	for i, step := range []string{"before", "after"} {
		var whole bool
		x.Checkpoint[i], whole = checkpointCDI(read(runjson.ID("kubelet-checkpoint-"+step), "kubelet-checkpoint", step+"/checkpoint.json"), x.UID)
		x.Unread[i] = !whole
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
	replay := Replay{UID: rclaim,
		Reply: read("prepare-relay-r", "harness-log", "after/prepare-relay-r.json"), Spec: spec, Config: config}
	var known bool
	replay.Revoked, known = revoked(t, stateDB("before/state"), rclaim)
	replay.Unread = !known
	held, ok := holder(t, stateDB("after/state-relay-r"), rclaim)
	replay.Holder, replay.Checked = held != "", checked && ok
	obs = append(obs, RevokedReplayRejected(replay))
	if r.Variant == "starting" {
		var claim resourceapi.ResourceClaim
		_ = json.Unmarshal(read("c6-claim", "api-snapshot", "after/c6-claim.json"), &claim)
		f := Forcing{UID: string(claim.UID), Block: x.Claims[0][x.UID], Written: device(claim),
			Results: PreparedAgain(inBoot(x.Node, x.Boots[1]), string(claim.UID))}
		f.Spec, f.Config, checked = nodeFiles(read("c6-files", "harness-log", "after/c6-files.txt"))
		db := stateDB("after/state-c6")
		held, ok := holder(t, db, f.UID)
		f.Holder, f.Checked = held != "", checked && ok
		f.State = storedBlock(t, db, path.Base(f.Block)).State
		obs = append(obs, QuarantinedRejected(f))
	}
	r.Observations = obs
	r.JudgeD11()
	return obs
}

// labRaw reads what d11.sh collected in dir/raw and lists each file it
// reads in r's files.
type labRaw struct {
	t   *testing.T
	r   *VariantRun
	dir string
}

// read returns the bytes of name, nil when it cannot be read.
func (l labRaw) read(id runjson.ID, kind runjson.FileKind, name string) []byte {
	b, err := os.ReadFile(filepath.Join(l.dir, "raw", name))
	if err != nil {
		l.t.Logf("%s: %v", name, err)
		return nil
	}
	if err := l.r.Save(l.dir, id, kind, path.Join("raw", name), b); err != nil {
		l.t.Fatal(err)
	}
	return b
}

// fileID is the ID by which a file is listed that has no other.
func fileID(name string) runjson.ID {
	return runjson.ID(strings.NewReplacer("/", "-", ".", "-").Replace(name))
}

// field returns field i of name, "" when it has none.
func (l labRaw) field(kind runjson.FileKind, name string, i int) string {
	f := strings.Fields(string(l.read(fileID(name), kind, name)))
	if len(f) <= i {
		return ""
	}
	return f[i]
}

// record returns the event record in name.
func (l labRaw) record(id runjson.ID, kind runjson.FileKind, name string) []events.Event {
	r, err := ReadEvents(bytes.NewReader(l.read(id, kind, name)))
	if err != nil {
		l.t.Fatal(err)
	}
	return r
}

// stateDB returns the path of the copy of state.db that d11.sh took as
// name.db, or "" when the one it took right after differs: a write of
// dra-voip-node may have fallen into either.
func (l labRaw) stateDB(name string) string {
	b := l.read(fileID(name+".db"), "state-db", name+".db")
	if len(b) == 0 || !bytes.Equal(b, l.read(fileID(name+"-again.db"), "state-db", name+"-again.db")) {
		l.t.Logf("%s.db: none, or not the same as the copy after it", name)
		return ""
	}
	return filepath.Join(l.dir, "raw", name+".db")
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
	claim := `{"metadata":{"uid":%q},"status":{"allocation":{"devices":{"results":[{"pool":"p","device":"b0"}]}}}}`
	// read reports whether the observation of kind has no reason with text.
	read := func(obs []Observation, kind, text string) bool {
		i := slices.IndexFunc(obs, func(o Observation) bool { return o.Kind == kind })
		return !slices.ContainsFunc(obs[i].Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), text) })
	}
	for _, tc := range []struct {
		differs, empty string
		want           [3]bool
	}{
		{"", "", [3]bool{true, true, true}},
		{"before/state", "", [3]bool{false, true, true}},
		{"after/state-relay-r", "", [3]bool{true, false, true}},
		{"after/state-c6", "", [3]bool{true, true, false}},
		{"", "relay-r.txt", [3]bool{false, true, true}},
		{"", "relay-1.txt", [3]bool{true, true, true}},
	} {
		dir := t.TempDir()
		raw := map[string][]byte{"relay-r.txt": []byte("relay-r-claim " + uid + "\n"),
			"after/relay-r-files.txt": []byte("checked\n"), "after/c6-files.txt": []byte("checked\n"),
			"relay-1.txt": []byte("relay-1-claim c1\n"), "before/claims.json": []byte(`{"kind":"List","items":[` + fmt.Sprintf(claim, "c1") + `]}`),
			"after/claims.json":   []byte(`{"kind":"List","items":[` + fmt.Sprintf(claim, "c1") + `,` + fmt.Sprintf(claim, "c2") + `]}`),
			"after/c6-claim.json": fmt.Appendf(nil, claim, "n1")}
		for _, c := range copies {
			raw[c+".db"], raw[c+"-again.db"] = b, b
		}
		if tc.differs != "" {
			raw[tc.differs+"-again.db"] = append(slices.Clone(b), 0)
		}
		if tc.empty != "" {
			raw[tc.empty] = nil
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
		got := [3]bool{read(obs, "d11-revoked-replay-rejected", "revocation"), read(obs, "d11-revoked-replay-rejected", "were not all read"),
			read(obs, "d11-quarantined-new-uid-rejected", "were not all read")}
		if got != tc.want {
			t.Errorf("%q differs, %q empty: revocation, relay-r's and C6's state.db read %v, want %v", tc.differs, tc.empty, got, tc.want)
		}
		// Claim c2 is new after the reset, and no checkpoint was read.
		if r.Verdict.Value != "FAIL" {
			t.Errorf("%q differs, %q empty: %s %q, want FAIL", tc.differs, tc.empty, r.Verdict.Value, r.Verdict.Reasons)
		}
	}
}

// TestJudgeD11Cut cuts the hashes from before the reset, the checkpoints
// and the container's hash after each byte: neither
// d11-rebuild-before-register nor d11-same-cdi fails for it.
func TestJudgeD11Cut(t *testing.T) {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("e")))
	log := func(record []events.Event) string {
		var b strings.Builder
		for _, e := range record {
			line, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s%s\n", events.Prefix, line)
		}
		return strings.NewReplacer(`"s1"`, `"`+sum+`"`, `"e1"`, `"`+sum+`"`).Replace(b.String())
	}
	node := append(rebuildRecord(), stamp(record("prepare-result", `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`), 2000)...)
	node[7].Seq = 8
	checkpoint := `{"Data":"{\"ClaimInfoStateList\":[{\"ClaimUID\":\"c1\",\"DriverState\":{\"dra.voip\":{\"Devices\":[{\"CDIDeviceIDs\":[\"dra.voip/endpoint=claim-c1\"]}]}}}]}","Checksum":1}`
	whole := map[string]string{"relay-1.txt": "relay-1-claim c1\n", "before/boot-id.txt": "old\n", "after/boot-id.txt": "new\n",
		"before/files.txt": sum + "  " + d11Spec + "\n" + sum + "  " + d11Endpoint + "\n", "before/relay-1-containers.txt": "0\n",
		"before/checkpoint.json": checkpoint, "after/checkpoint.json": checkpoint, "after/container-endpoint-sha256.txt": sum + "\n",
		"after/dra-voip-node.log": log(node), "after/observer.txt": log(observerRecord()), "after/journal.txt": started(51)}
	judge := func(name, content string) []Observation {
		dir := t.TempDir()
		for n, c := range whole {
			if n == name {
				c = content
			}
			p := filepath.Join(dir, "raw", n)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(c), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		return judgeD11(t, &VariantRun{Run: runjson.Run{Variant: "prepared"}}, dir)[:2]
	}
	for _, o := range judge("", "") {
		if o.Result != "holds" {
			t.Errorf("whole files: %s %s %q, want holds", o.Kind, o.Result, o.Reasons)
		}
	}
	none := fmt.Sprintf("%x\n", sha256.Sum256(nil))
	for _, name := range []string{"before/files.txt", "before/checkpoint.json", "after/checkpoint.json", "after/container-endpoint-sha256.txt"} {
		cuts := []string{none}
		for n := range whole[name] {
			cuts = append(cuts, whole[name][:n])
		}
		for _, c := range cuts {
			for _, o := range judge(name, c) {
				if o.Result == "fail" {
					t.Errorf("%s is %q: %s fails: %q", name, c, o.Kind, o.Reasons)
				}
			}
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

// claimSums returns the SHA-256 by path of claim uid's CDI spec and
// endpoint.json in b, sha256sum's output, without a path cut short.
func claimSums(b []byte, uid string) map[string]string {
	all, out := sums(b), map[string]string{}
	for _, p := range []string{path.Join(files.CDIDir, files.CDIFileName(uid)), path.Join(files.ClaimsDir, uid, files.EndpointName)} {
		if sum, ok := all[p]; ok {
			out[p] = sum
		}
	}
	return out
}

// containerSum returns sum, or "" when it is cut short or is that of no
// bytes, which sha256sum gives when the read before it failed.
func containerSum(sum string) string {
	if len(sum) != 2*sha256.Size || sum == fmt.Sprintf("%x", sha256.Sum256(nil)) {
		return ""
	}
	return sum
}

// allocated returns each claim's UID in kubectl's list b with the pool and
// device it is allocated, "" for none, or nil if b is not a list.
func allocated(t *testing.T, b []byte) map[string]string {
	var list resourceapi.ResourceClaimList
	if err := json.Unmarshal(b, &list); err != nil || list.Kind != "List" {
		t.Logf("claims: %v, kind %q, want List", err, list.Kind)
		return nil
	}
	out := map[string]string{}
	for _, c := range list.Items {
		out[string(c.UID)] = device(c)
	}
	return out
}

func TestAllocated(t *testing.T) {
	for _, tc := range []struct {
		name, claims string
		want         map[string]string
	}{
		{"no claims", `{"apiVersion": "v1", "items": [], "kind": "List"}`, map[string]string{}},
		{"two claims", `{"kind": "List", "items": [{"metadata": {"uid": "c1"}},
{"metadata": {"uid": "c2"}, "status": {"allocation": {"devices": {"results": [{"pool": "p", "device": "b0"}]}}}}]}`, map[string]string{"c1": "", "c2": "p/b0"}},
		{"an empty object", `{}`, nil},
		{"null", `null`, nil},
		{"an error", `{"kind": "Status", "status": "Failure"}`, nil},
		{"not read", ``, nil},
	} {
		if got := allocated(t, []byte(tc.claims)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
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

// revoked reports whether state.db at db holds uid's revocation, and
// whether that could be read; without a uid it cannot.
func revoked(t *testing.T, db, uid string) (ok, read bool) {
	read = viewD11(t, db, func(tx *state.LocalTx) (err error) {
		_, ok, err = tx.Claim(state.Revoked, uid)
		return err
	})
	return ok, read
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

// storedBlock returns worker-a's block in state.db at db.
func storedBlock(t *testing.T, db, block string) state.BlockRecord {
	var b state.BlockRecord
	viewD11(t, db, func(tx *state.LocalTx) (err error) {
		b, _, err = tx.Block(d11Record, block)
		return err
	})
	return b
}
