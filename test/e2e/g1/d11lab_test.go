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
	"io/fs"
	"os"
	"os/exec"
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
	"github.com/thc1006/dra-voip/pkg/endpoint"
	"github.com/thc1006/dra-voip/test/e2e/kind"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// d11Variants are D11-G1's variants.
var d11Variants = []string{"starting", "prepared", "register-early"}

// TestD11 runs D11-G1's variants on the lab.
//
//	LAB_HOST=host go test ./test/e2e/g1 -tags e2e -count=1 -timeout 120m -run 'TestD11$' -args -env=lab -evidence=DIR -stage=STAGE -purpose=formal
func TestD11(t *testing.T) {
	labCase(t, labSpec{caseID: "D11-G1", variants: d11Variants, images: StageImages, judge: judgeD11})
}

// labSpec is a case that d11.sh runs on the lab: its variants, the image
// records of the stage that a formal run checks and the judge of a run.
type labSpec struct {
	caseID           string
	variants, images []string
	judge            func(*testing.T, *VariantRun, string) []Observation
	// inputs, if set, copies to host what a run of the attempt in dir needs
	// besides the stage and returns the variables d11.sh takes for it.
	inputs func(t *testing.T, host, dir string, r *runjson.Run) []string
}

// labCase runs the variants of c on the lab in the order the seed
// draws, each with hack/lab/d11.sh on the lab host LAB_HOST (ssh config
// LAB_SSH_CONFIG, as hack/lab/lab.sh takes them) from the stage directory
// STAGE there, judges each with judge, writes the attempt's summary and
// fails t unless it is PASS. A formal run first checks the stage's image
// records against HEAD.
func labCase(t *testing.T, c labSpec) {
	host := os.Getenv("LAB_HOST")
	if *env != "lab" || *evidence == "" || *stage == "" || host == "" {
		t.Fatalf("needs -env=lab, -evidence, -stage and LAB_HOST, not %q, %q, %q and %q", *env, *evidence, *stage, host)
	}
	if *purpose != "formal" && *purpose != "check" {
		t.Fatalf("-purpose is %q, want formal or check", *purpose)
	}
	dir := filepath.Join(*evidence, c.caseID)
	if *purpose == "formal" {
		formalImages(t, host, dir, c.images)
	}
	a, s := plan(t, dir, c.caseID, c.variants)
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
			vr := d11(t, host, filepath.Join(dir, v), r, c)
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
	t.Logf("%s series %d attempt %d: %s %q", c.caseID, a.Series, a.Attempt, sum.Verdict, sum.Reasons)
}

// formalImages refuses a formal run unless the tree is clean and the
// images in the stage were built from HEAD, and keeps the stage's records
// of them, names, in dir/images.
func formalImages(t *testing.T, host, dir string, names []string) {
	head, err := CleanHead(".")
	if err == nil {
		err = os.MkdirAll(filepath.Join(dir, "images"), 0o755)
	}
	if err != nil {
		t.Fatal(err)
	}
	records := map[string][]byte{}
	for _, name := range names {
		b, err := kind.Command(".", "ssh", append(sshArgs(host), "--", "cat", path.Join(*stage, name))...)
		if err == nil {
			err = os.WriteFile(filepath.Join(dir, "images", name), b, 0o644)
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		records[name] = b
	}
	if err := FormalImages(records, head, names); err != nil {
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
// collected to dir/raw and judges it as a run of c.
func d11(t *testing.T, host, dir string, r0 runjson.Run, c labSpec) VariantRun {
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
	vars := []string{"LAB_PURPOSE=" + string(r.Purpose)}
	if c.inputs != nil {
		vars = append(vars, c.inputs(t, host, filepath.Dir(dir), &r.Run)...)
	}
	cmd := slices.Concat(ssh, []string{"--", "env"}, vars, []string{path.Join(*stage, "d11.sh"), string(r.Variant), *stage, out})
	log, stopErr := kind.Command(".", "ssh", cmd...)
	if err := errors.Join(os.MkdirAll(filepath.Join(dir, "raw"), 0o755), os.WriteFile(filepath.Join(dir, "d11.log"), log, 0o644)); err != nil {
		t.Fatal(err)
	}
	pull := append([]string{"-o", "pipefail", "-c", `ssh "$@" | tar -x -C "$0"`, filepath.Join(dir, "raw")}, append(ssh, "--", "tar", "-C", out, "-cf", "-", ".")...)
	_, pullErr := kind.Command(".", "bash", pull...)
	r.Observations = c.judge(t, &r, dir)
	if err := errors.Join(stopErr, pullErr); err != nil {
		t.Log(err)
		r.NotRecorded("lab-driver", stopped(dir, stopErr, pullErr))
	}
	if err := errors.Join(RecordLab(&r, dir), RecordRanOn(&r, dir)); err != nil {
		r.NotRecorded("lab-record", err)
	}
	r.End = time.Now().UTC()
	if err := r.Write(dir); err != nil {
		t.Fatal(err)
	}
	return r
}

// stopped says how d11.sh, or the copy of what it collected, ended, and
// the last step in dir/raw/steps.txt.
func stopped(dir string, stopErr, pullErr error) error {
	steps, _ := os.ReadFile(filepath.Join(dir, "raw", "steps.txt"))
	last := "none"
	for l := range strings.Lines(string(steps)) {
		if at, step, _ := strings.Cut(strings.TrimSpace(l), " "); step != "" {
			if _, err := time.Parse(time.RFC3339, at); err == nil {
				last = step
			}
		}
	}
	exit := func(err error) string {
		if err == nil {
			return "ok"
		}
		if e, ok := errors.AsType[*exec.ExitError](err); ok {
			return e.Error()
		}
		return fmt.Sprintf("%+q", err.Error())
	}
	return fmt.Errorf("d11.sh: %s, the copy of its files: %s, the last step: %+q", exit(stopErr), exit(pullErr), last)
}

// joinLogs joins the records of dra-voip-node's previous and current log.
// While kubelet waits to start the container again, both logs are the same
// container's, and an event in both is taken once, also when one log is cut.
// One that only current has goes to its place among its process's events.
func joinLogs(previous, current []events.Event) []events.Event {
	type id struct {
		process, bootID string
		seq             uint64
		realtime        int64
	}
	idOf := func(e events.Event) id { return id{e.Process, e.BootID, e.Seq, e.Realtime} }
	in := map[id]bool{}
	for _, e := range previous {
		in[idOf(e)] = true
	}
	out := slices.Clone(previous)
	for _, e := range current {
		if in[idOf(e)] {
			continue
		}
		at := slices.IndexFunc(out, func(o events.Event) bool {
			return o.Process == e.Process && o.BootID == e.BootID && o.Seq > e.Seq
		})
		if at < 0 {
			at = len(out)
		}
		out = slices.Insert(out, at, e)
	}
	return out
}

// judgeD11 reads what d11.sh collected in dir/raw, lists it in r's files,
// judges it and sets r's verdict.
func judgeD11(t *testing.T, r *VariantRun, dir string) []Observation {
	raw := labRaw{t, r, dir, map[string]string{}}
	nodeLogs := []string{previousLog, "after/dra-voip-node.log"}
	read, field, record, stateDB := raw.read, raw.field, raw.record, raw.stateDB
	uid := field("harness-log", "relay-1.txt", 1)
	previous := record("dra-voip-node-previous", "component-log", nodeLogs[0])
	read("dra-voip-node-followed", "component-log", followedLog)
	if followed, ok := uncutRecord(dir); ok {
		previous = followed
		delete(raw.broken, previousLog)
	}
	x := Reset{UID: uid, Files: claimSums(read("files-before", "cdi-spec", "before/files.txt"), uid),
		Boots:      [2]string{field("kernel-state", "before/boot-id.txt", 0), field("kernel-state", "after/boot-id.txt", 0)},
		NodeBoots:  [2]string{field("harness-log", "before/node-boot-id.txt", 0), field("harness-log", "after/node-boot-id.txt", 0)},
		Node:       joinLogs(previous, record("dra-voip-node-after", "component-log", nodeLogs[1])),
		Observer:   record("observer-readings", "observer-readings", "after/observer.txt"),
		CDIFS:      field("harness-log", "before/cdi-fs.txt", 0),
		Journal:    string(read("journal-after", "component-log", "after/journal.txt")),
		Containers: int(raw.count("before/relay-1-containers.txt")),
		Container:  containerSum(field("harness-log", "after/container-endpoint-sha256.txt", 0))}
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
	obs := []Observation{RebuildBeforeRegister(x), SameCDI(x, r.Variant == "prepared" || r.Variant == "register-early"), NoNewAllocation(x), BootChanged(x)}
	raw.void(&obs[0], append(nodeLogs, "after/observer.txt")...)
	raw.void(&obs[1], nodeLogs...)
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
	if r.Variant == "starting" || r.Variant == "serving" {
		var claim resourceapi.ResourceClaim
		_ = json.Unmarshal(read("c6-claim", "api-snapshot", "after/c6-claim.json"), &claim)
		f := Forcing{UID: string(claim.UID), Block: x.Claims[0][x.UID], Written: device(claim),
			Results: PreparedAgain(inBoot(x.Node, x.Boots[1]), string(claim.UID))}
		f.Spec, f.Config, checked = nodeFiles(read("c6-files", "harness-log", "after/c6-files.txt"))
		db := stateDB("after/state-c6")
		held, ok := holder(t, db, f.UID)
		b, stored := storedBlock(t, db, path.Base(f.Block))
		f.Holder, f.State, f.Stored, f.Checked = held != "", b.State, stored, checked && ok
		o := QuarantinedRejected(f)
		raw.void(&o, nodeLogs...)
		obs = append(obs, o)
	}
	if r.Variant == "serving" {
		obs = append(obs, judgeServing(raw, x.Claims[0][x.UID])...)
	}
	r.Observations = obs
	r.JudgeD11()
	return obs
}

// labRaw reads what d11.sh collected in dir/raw and lists each file it
// reads in r's files. broken says of a file that is there what of it could
// not be read.
type labRaw struct {
	t      *testing.T
	r      *VariantRun
	dir    string
	broken map[string]string
}

// read returns the bytes of name, nil when it cannot be read or listed.
func (l labRaw) read(id runjson.ID, kind runjson.FileKind, name string) []byte {
	b, err := os.ReadFile(filepath.Join(l.dir, "raw", name))
	if err == nil {
		err = l.r.Save(l.dir, id, kind, path.Join("raw", name), b)
	}
	if err != nil {
		l.t.Logf("%s: %v", name, err)
		if !errors.Is(err, fs.ErrNotExist) {
			l.broken[name] = name + " could not be read or listed"
		}
		return nil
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

// count returns the number that name starts with, -1 when it has none.
func (l labRaw) count(name string) int64 {
	n, err := strconv.ParseInt(l.field("harness-log", name, 0), 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// record returns the event record in name without the lines that cannot
// be read, which it notes in l.broken.
func (l labRaw) record(id runjson.ID, kind runjson.FileKind, name string) []events.Event {
	var r []events.Event
	var errs []error
	for e, err := range eventLines(bytes.NewReader(l.read(id, kind, name))) {
		if err != nil {
			errs = append(errs, err)
			continue
		}
		r = append(r, e)
	}
	if len(errs) > 0 {
		l.broken[name] = fmt.Sprintf("%s has unreadable event lines: %d, the first %+q", name, len(errs), errs[0].Error())
	}
	return r
}

// void adds to o, which read the files names, a void for each that is in
// l.broken. A fail stays.
func (l labRaw) void(o *Observation, names ...string) {
	for _, name := range names {
		if l.broken[name] == "" {
			continue
		}
		o.Reasons = append(o.Reasons, runjson.Reason("observation-requirement/"+o.Kind+": "+l.broken[name]))
		if o.Result == "holds" {
			o.Result = "void"
		}
	}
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

// TestLabRawUnread has a log that is there and cannot be read, here a
// directory, and one that is not there.
func TestLabRawUnread(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "raw", "unread.log"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]runjson.JudgmentResult{"unread.log": "void", "none.log": "holds"} {
		raw := labRaw{t, &VariantRun{}, dir, map[string]string{}}
		o := Observation{Kind: "k", Result: "holds"}
		record := raw.record("log", "component-log", name)
		raw.void(&o, name)
		if len(record) != 0 || o.Result != want {
			t.Errorf("%s: %d events, %s %q, want %s", name, len(record), o.Result, o.Reasons, want)
		}
	}
}

// TestJudgeD11BrokenLine breaks a line of a record that judgeD11 reads: the
// observations that read it are void, the others and a fail stay. A whole
// state.db without the relay's block fails.
func TestJudgeD11BrokenLine(t *testing.T) {
	const node, observer = "after/dra-voip-node.log", "after/observer.txt"
	claim := func(uid, device string) string {
		return `{"metadata":{"uid":"` + uid + `"},"status":{"allocation":{"devices":{"results":[{"device":"` + device + `"}]}}}}`
	}
	db, block := blockDB(t, state.BlockRecord{State: "Quarantined", StateBootID: "b9cec4c4-0000-4000-8000-00000000000a"})
	noBlock := newDB(t, func(tx *state.LocalTx) error { return tx.CreateRecord(d11Record, state.Gen{Incarnation: 1}) })
	noRecord := newDB(t, func(*state.LocalTx) error { return nil })
	checkpoint := `{"data":"{\"ClaimInfoStateList\":[{\"ClaimUID\":\"c1\",\"DriverState\":{\"dra.voip\":{\"Devices\":[{\"CDIDeviceIDs\":[\"dra.voip/endpoint=claim-c1\"]}]}}}]}"}`
	for _, tc := range []struct {
		name, file string
		line       int
		early      bool
		device, db string
		want       string
		verdict    runjson.VerdictValue
	}{
		{"none", "", 0, false, block, db, "holds holds holds holds", "INVALID"},
		{"dra-voip-node's last line", node, 9, false, block, db, "void void holds void", "INVALID"},
		{"dra-voip-node's last line, another device", node, 9, false, "b1", db, "void void fail void", "FAIL"},
		{"dra-voip-node's last line, register first", node, 9, true, block, db, "fail void holds void", "FAIL"},
		{"the observer's last line", observer, 8, false, block, db, "void holds holds holds", "INVALID"},
		{"no block after the reset", "", 0, false, block, noBlock, "holds holds holds fail", "FAIL"},
		{"no record after the reset", "", 0, false, block, noRecord, "holds holds holds fail", "FAIL"},
	} {
		x := d11Reset()
		x.Node = append(x.Node, stamp(record("prepare-result", `{"claim":"n1","error":"BlockHeld: no"}`, "prepare", `{}`), 2000)...)
		x.Node[7].Seq, x.Node[8].Seq = 8, 9
		if tc.early {
			registerFirst(&x)
		}
		dir := t.TempDir()
		raw := map[string]string{"relay-1.txt": "relay-1-claim c1\n", "before/files.txt": "s1  " + d11Spec + "\ne1  " + d11Endpoint + "\n",
			"before/boot-id.txt": "old\n", "after/boot-id.txt": "new\n", "before/node-boot-id.txt": "old", "after/node-boot-id.txt": "new",
			"before/checkpoint.json": checkpoint, "after/checkpoint.json": checkpoint, "before/claims.json": `{"kind":"List","items":[` + claim("c1", block) + `]}`,
			"after/claims.json": `{"kind":"List","items":[` + claim("c1", tc.device) + `]}`, "after/journal.txt": x.Journal,
			"after/c6-claim.json": claim("n1", block), "after/c6-files.txt": "checked\n", "after/state-c6.db": tc.db, "after/state-c6-again.db": tc.db}
		for name, record := range map[string][]events.Event{node: x.Node, observer: x.Observer} {
			for i, e := range record {
				b, err := json.Marshal(e)
				if err != nil {
					t.Fatal(err)
				}
				if name == tc.file && i+1 == tc.line {
					b = b[:len(b)/2]
				}
				raw[name] += events.Prefix + string(b) + "\n"
			}
		}
		for name, s := range raw {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: "starting"}}
		obs := judgeD11(t, &r, dir)
		// Without relay-r the fifth is void in each case.
		if got := fmt.Sprintf("%s %s %s %s", obs[0].Result, obs[1].Result, obs[2].Result, obs[5].Result); got != tc.want || r.Verdict.Value != tc.verdict {
			t.Errorf("%s: %s and %s %q, want %s and %s", tc.name, got, r.Verdict.Value, r.Verdict.Reasons, tc.want, tc.verdict)
		}
		named := slices.ContainsFunc(obs[0].Reasons, func(s runjson.Reason) bool {
			return strings.Contains(string(s), tc.file+" has unreadable event lines: 1, ")
		})
		if tc.file != "" && !named {
			t.Errorf("%s: %q does not name %s", tc.name, obs[0].Reasons, tc.file)
		}
	}
}

// newDB returns the bytes of a new state.db that f wrote to.
func newDB(t *testing.T, f func(*state.LocalTx) error) string {
	dir := t.TempDir()
	if err := state.CreateDB(dir, "4c4c4544-0000-1010-8000-b3c04f4b4b32"); err != nil {
		t.Fatal(err)
	}
	db, err := state.OpenDB(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(state.Update(db, f), db.Close()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, state.DBName))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// d11Record is the name of worker-a's record in the tests' state.db.
const d11Record = "demo.10.77.0.11"

// blockDB returns the bytes of a state.db in which b is worker-a's block,
// and the block's name.
func blockDB(t *testing.T, b state.BlockRecord) (string, string) {
	b.Def = []string{endpoint.SchemaLine, "realm=demo", "localIP=10.77.0.11", "advertisedIP=192.0.2.11", "media=udp:40000-40099",
		"gateIngress=udp:10.77.0.11:5070", "relayBackend=tcp:127.0.0.1:2223", "kamailioSetID=1", "authority=dra"}
	db := newDB(t, func(tx *state.LocalTx) error {
		return errors.Join(tx.CreateRecord(d11Record, state.Gen{Incarnation: 1}), tx.AddBlock(d11Record, b))
	})
	return db, endpoint.NameOf([]byte(strings.Join(b.Def, "\n") + "\n"))
}

// TestJudgeD11Followed cuts dra-voip-node's log of the boot before at event
// 2 of its process P0, a self-check. Only a whole followed log with that
// event leaves the checks that read the log, and RecordRanOn, without a void
// for the cut, and the self-check noted.
func TestJudgeD11Followed(t *testing.T) {
	event := func(process string, seq int) string {
		kind := "register"
		if seq == 2 {
			kind = "self-check"
		}
		return fmt.Sprintf(`%s{"seq":%d,"process":"%s","bootID":"old","kind":"%s"}`+"\n", events.Prefix, seq, process, kind)
	}
	const cut = events.Prefix + `{"seq":2,"process":"P0`
	for _, tc := range []struct {
		name, previous, followed string
		void                     bool
	}{
		{"none", event("P0", 1) + cut, "", true},
		{"it has the cut event", event("P0", 1) + cut, event("P0", 1) + event("P0", 2), false},
		{"it goes on after the cut event", event("P0", 1) + cut, event("P0", 1) + event("P0", 2) + event("P0", 3), false},
		{"it ends before the cut event", event("P0", 1) + cut, event("P0", 1), true},
		{"it lacks the cut event", event("P0", 1) + cut, event("P0", 1) + event("P0", 3), true},
		{"it is of another process", event("P0", 1) + cut, event("P1", 1) + event("P1", 2), true},
		{"another process comes first in it", event("P0", 1) + cut, event("P1", 1) + event("P0", 1), true},
		{"another process follows in it", event("P0", 1) + cut, event("P0", 1) + event("P1", 1), true},
		{"it has a gap after the cut event", event("P0", 1) + cut, event("P0", 1) + event("P0", 2) + event("P0", 4), true},
		{"two lines are cut", event("P0", 1) + cut + "\n" + cut, event("P0", 1) + event("P0", 2) + event("P0", 3), true},
		{"the cut line is not the last", event("P0", 1) + cut + "\n" + event("P1", 1), event("P0", 1) + event("P1", 1) + event("P1", 2), true},
		{"it is cut too", event("P0", 1) + cut, event("P0", 1) + event("P0", 2) + cut, true},
		{"no whole line before the cut", cut, event("P0", 1) + event("P0", 2), true},
	} {
		dir := t.TempDir()
		files := ranOnFiles()
		files[previousLog] = tc.previous
		if tc.followed != "" {
			files[followedLog] = tc.followed
		}
		for name, s := range files {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		r := VariantRun{Run: runjson.Run{Variant: "starting"}}
		obs := judgeD11(t, &r, dir)
		for _, i := range []int{0, 1, 5} { // the three that read the node logs
			got := slices.ContainsFunc(obs[i].Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), "unreadable event lines") })
			if got != tc.void {
				t.Errorf("%s: %s void for the cut line: %v, want %v: %q", tc.name, obs[i].Kind, got, tc.void, obs[i].Reasons)
			}
		}
		if err := RecordRanOn(&r, dir); (err != nil) != tc.void {
			t.Errorf("%s: RecordRanOn: %v, want an error %v", tc.name, err, tc.void)
		}
		noted := slices.ContainsFunc(r.DRAVoIP.SelfChecks, func(s SelfCheck) bool { return s.Process == "P0" })
		if noted == tc.void {
			t.Errorf("%s: the self-check that was cut is noted: %v, want %v", tc.name, noted, !tc.void)
		}
	}
}

func TestJudgeD11StateDB(t *testing.T) {
	const uid = "b9cec4c4-0000-4000-8000-000000000001"
	// revocation is a state.db with uid's revocation and the records.
	revocation := func(records ...string) []byte {
		return []byte(newDB(t, func(tx *state.LocalTx) error {
			_, err := tx.AddClaim(state.Revoked, uid, state.ClaimEntry{Time: 1, Source: state.SourceUnprepare})
			for _, r := range records {
				err = errors.Join(err, tx.CreateRecord(r, state.Gen{Incarnation: 1}))
			}
			return err
		}))
	}
	b, bare := revocation(d11Record), revocation()
	copies := []string{"before/state", "after/state-relay-r", "after/state-c6"}
	claim := `{"metadata":{"uid":%q},"status":{"allocation":{"devices":{"results":[{"pool":"p","device":"b0"}]}}}}`
	// read reports whether the observation of kind has no reason with text.
	read := func(obs []Observation, kind, text string) bool {
		i := slices.IndexFunc(obs, func(o Observation) bool { return o.Kind == kind })
		return !slices.ContainsFunc(obs[i].Reasons, func(s runjson.Reason) bool { return strings.Contains(string(s), text) })
	}
	for _, tc := range []struct {
		differs, bare, empty string
		want                 [3]bool
	}{
		{"", "", "", [3]bool{true, true, true}},
		{"before/state", "", "", [3]bool{false, true, true}},
		{"after/state-relay-r", "", "", [3]bool{true, false, true}},
		{"after/state-c6", "", "", [3]bool{true, true, false}},
		{"", "before/state", "", [3]bool{true, true, true}},
		{"", "after/state-relay-r", "", [3]bool{true, false, true}},
		{"", "after/state-c6", "", [3]bool{true, true, false}},
		{"", "", "relay-r.txt", [3]bool{false, true, true}},
		{"", "", "relay-1.txt", [3]bool{true, true, true}},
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
		if tc.bare != "" {
			raw[tc.bare+".db"], raw[tc.bare+"-again.db"] = bare, bare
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
		for _, c := range copies {
			sum := runjson.SHA256(fmt.Sprintf("%x", sha256.Sum256(raw[c+".db"])))
			if !slices.ContainsFunc(r.Files, func(f runjson.File) bool {
				return f.Path == runjson.RelPath("raw/"+c+".db") && f.Kind == "state-db" && f.SHA256 == sum
			}) {
				t.Errorf("%q differs: no raw/%s.db of kind state-db and SHA-256 %s in %+v", tc.differs, c, sum, r.Files)
			}
		}
		got := [3]bool{read(obs, "d11-revoked-replay-rejected", "revocation"), read(obs, "d11-revoked-replay-rejected", "were not all read"),
			read(obs, "d11-quarantined-new-uid-rejected", "were not all read")}
		if got != tc.want {
			t.Errorf("%q differs, %q without a record, %q empty: revocation, relay-r's and C6's state.db read %v, want %v", tc.differs, tc.bare, tc.empty, got, tc.want)
		}
		// Claim c2 is new after the reset, and no checkpoint was read.
		if r.Verdict.Value != "FAIL" {
			t.Errorf("%q differs, %q empty: %s %q, want FAIL", tc.differs, tc.empty, r.Verdict.Value, r.Verdict.Reasons)
		}
	}
}

// TestHolder looks for a holder and a block in a state.db whose one block
// uid holds, in one without a record, and in one whose first record cannot
// be read.
func TestHolder(t *testing.T) {
	const uid, other = "b9cec4c4-0000-4000-8000-000000000001", "b9cec4c4-0000-4000-8000-000000000002"
	data, block := blockDB(t, state.BlockRecord{State: "Quarantined", StateBootID: "b9cec4c4-0000-4000-8000-00000000000a", ClaimUID: uid})
	dir := t.TempDir()
	for name, b := range map[string]string{"whole": data, "bare": newDB(t, func(*state.LocalTx) error { return nil }), "broken": data} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := bolt.Open(filepath.Join(dir, "broken"), 0o600, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = db.Update(func(tx *bolt.Tx) error {
		first, err := tx.Bucket([]byte("rec")).CreateBucket([]byte("demo.10.77.0.10"))
		if err != nil {
			return err
		}
		blocks, err := first.CreateBucket([]byte("blocks"))
		if err != nil {
			return err
		}
		return blocks.Put([]byte("ep-0"), []byte("x"))
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		db, uid, held string
		heldKnown     bool
		block, state  string
		blockKnown    bool
	}{
		{"whole", uid, block, true, block, "Quarantined", true},
		{"whole", other, "", true, "ep-0", "", true},
		{"bare", uid, "", false, block, "", true},
		{"broken", uid, block, false, block, "Quarantined", true},
		{"broken", other, "", false, "ep-0", "", false},
		{"none", uid, "", false, block, "", false},
	} {
		db := filepath.Join(dir, tc.db)
		if held, known := holder(t, db, tc.uid); held != tc.held || known != tc.heldKnown {
			t.Errorf("%s: claim %s holds %q, known %v; want %q, %v", tc.db, tc.uid, held, known, tc.held, tc.heldKnown)
		}
		if b, known := storedBlock(t, db, tc.block); b.State != tc.state || known != tc.blockKnown {
			t.Errorf("%s: block %s is %q, known %v; want %q, %v", tc.db, tc.block, b.State, known, tc.state, tc.blockKnown)
		}
	}
}

// eventLog is a log that holds record.
func eventLog(t *testing.T, record []events.Event) string {
	var b strings.Builder
	for _, e := range record {
		line, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s%s\n", events.Prefix, line)
	}
	return b.String()
}

// TestJoinLogs has a current log of the same process, of the next one or
// of the next boot, whose events are numbered from 1 again.
func TestJoinLogs(t *testing.T) {
	log := func(process, boot string, seqs ...uint64) []events.Event {
		var out []events.Event
		for _, s := range seqs {
			out = append(out, events.Event{Process: process, BootID: boot, Seq: s})
		}
		return out
	}
	previous := log("1", "a", 1, 3)
	for _, tc := range []struct {
		name          string
		current, want []events.Event
	}{
		{"same process", log("1", "a", 1, 2, 3, 4), log("1", "a", 1, 2, 3, 4)},
		{"next process", log("2", "a", 1, 2), append(log("1", "a", 1, 3), log("2", "a", 1, 2)...)},
		{"next boot", log("1", "b", 1, 2), append(log("1", "a", 1, 3), log("1", "b", 1, 2)...)},
	} {
		if got := joinLogs(previous, tc.current); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestJudgeD11LogTwice has a previous log that is the current one again,
// which may lack its last events. The previous one may have a broken line.
func TestJudgeD11LogTwice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Reset)
		short  int // events that the current log lacks
		broken int // the line of the previous log that is not JSON, from 1
		want   runjson.JudgmentResult
	}{
		{"rebuilt and registered", func(*Reset) {}, 0, 0, "holds"},
		{"register first", registerFirst, 0, 0, "fail"},
		{"register first, the current log one event short", registerFirst, 1, 0, "fail"},
		{"register first, the first line broken", registerFirst, 0, 1, "fail"},
		{"register first, the second line broken", registerFirst, 0, 2, "fail"},
		{"the rebuild failed", func(r *Reset) { stops(r, rebuildError) }, 0, 0, "fail"},
	} {
		x := d11Reset()
		tc.change(&x)
		previous := strings.SplitAfter(eventLog(t, x.Node), "\n")
		if tc.broken > 0 {
			previous[tc.broken-1] = events.Prefix + "{\n"
		}
		dir := t.TempDir()
		for name, s := range map[string]string{"relay-1.txt": "relay-1-claim c1\n", "before/files.txt": "s1  " + d11Spec + "\ne1  " + d11Endpoint + "\n",
			"before/boot-id.txt": "old\n", "after/boot-id.txt": "new\n", previousLog: strings.Join(previous, ""), "after/dra-voip-node.log": eventLog(t, x.Node[:len(x.Node)-tc.short]),
			"after/observer.txt": eventLog(t, x.Observer), "after/journal.txt": x.Journal} {
			p := filepath.Join(dir, "raw", name)
			if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(s), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
		if o := judgeD11(t, &VariantRun{Run: runjson.Run{Variant: "prepared"}}, dir)[0]; o.Result != tc.want {
			t.Errorf("%s: %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// TestJudgeD11Cut cuts the hashes from before the reset, the checkpoints
// and the container's hash after each byte: neither
// d11-rebuild-before-register nor d11-same-cdi fails for it.
func TestJudgeD11Cut(t *testing.T) {
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte("e")))
	log := func(record []events.Event) string {
		return strings.NewReplacer(`"s1"`, `"`+sum+`"`, `"e1"`, `"`+sum+`"`).Replace(eventLog(t, record))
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

// viewD11 runs f on the copy of state.db at db, "" for none, and reports
// whether it could.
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

// storedBlocks returns the blocks of the records in the copy of state.db
// at db, the number of records, and whether all of them could be read.
func storedBlocks(t *testing.T, db string) (blocks []state.NamedBlock, records int, read bool) {
	read = viewD11(t, db, func(tx *state.LocalTx) error {
		var errs []error
		for _, r := range tx.Records() {
			b, err := tx.Blocks(r)
			blocks, records, errs = append(blocks, b...), records+1, append(errs, err)
		}
		return errors.Join(errs...)
	})
	return blocks, records, read
}

// holder returns the block that uid holds in state.db at db, if any, and
// whether that is known: a copy without a record does not show that uid
// holds none.
func holder(t *testing.T, db, uid string) (string, bool) {
	blocks, records, read := storedBlocks(t, db)
	i := slices.IndexFunc(blocks, func(b state.NamedBlock) bool { return b.ClaimUID == uid })
	if i < 0 {
		return "", read && records > 0
	}
	return blocks[i].Name, read
}

// storedBlock returns block name in state.db at db, and whether it is
// known: a copy that was read whole shows that the block is not there,
// also when it has no record.
func storedBlock(t *testing.T, db, name string) (state.BlockRecord, bool) {
	blocks, _, read := storedBlocks(t, db)
	i := slices.IndexFunc(blocks, func(b state.NamedBlock) bool { return b.Name == name })
	if i < 0 {
		return state.BlockRecord{}, read
	}
	return blocks[i].BlockRecord, true
}
