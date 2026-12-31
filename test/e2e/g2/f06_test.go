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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// execRun returns an exec variant of F06 that holds: the second
// voip-relay stopped at its bind, one RTPengine ran until the kill, and
// block b1 went to Quarantined.
func execRun() Exec {
	running := corev1.Pod{Status: corev1.PodStatus{Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
		ContainerStatuses: []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c1"}}}}
	ended := running
	ended.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "relay", ContainerID: "containerd://c1",
		State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, FinishedAt: metav1.NewTime(time.Unix(100, 0))}}}}
	r := numbered("block-state", `{"block":"b1","from":"Starting","to":"Serving"}`, "block-state", `{"block":"b1","from":"Serving","to":"Quarantined"}`)
	return Exec{Before: running, After: ended, Claim: secondStart().Claim,
		ExecContainer: "c1", ExecRC: 1, ExecOutput: "voip-relay run: gateIngress: listen udp 10.0.0.1:20000: bind: address already in use",
		Killed: Process{PID: 40, Ticks: 100, Comm: "rtpengine"}, KillTicks: 5000, KilledAt: time.Unix(99, 0), Alive: true,
		Samples:      []Process{{30, 90, "voip-relay"}, {40, 100, "rtpengine"}, {40, 100, "rtpengine"}},
		SampledUntil: time.Unix(101, 0), ListedAt: time.Unix(99, 0), LastPass: time.Unix(101, 0), Record: r, Mark: r[0],
		Quarantines: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "UnplannedEnd"}}}}
}

// runsOn makes relay-1's container of e run on until the samples end,
// 300 s after the kill.
func runsOn(e *Exec) {
	e.After, e.SampledUntil, e.ListedAt = e.Before, time.Unix(399, 0), time.Unix(399, 0)
}

func TestExec(t *testing.T) {
	add := func(e *Exec, kind, data string) {
		e.Record = append(e.Record, events.Event{Seq: uint64(len(e.Record) + 1), Realtime: int64(len(e.Record) + 1), Kind: kind, Data: json.RawMessage(data)})
	}
	// planned: relay-1 ended by plan before the kill, as in TestCrash.
	planned := func(e *Exec) {
		e.Alive, e.Quarantines, e.Record = false, nil, e.Record[:1]
		add(e, "block-state", `{"block":"b1","from":"Serving","to":"Draining"}`)
		add(e, "block-state", `{"block":"b1","from":"Draining","to":"Cleaning"}`)
		add(e, "external-lock", `{}`)
		e.Record[3].Realtime = e.SampledUntil.UnixNano()
		e.After.DeletionTimestamp = &metav1.Time{Time: time.Unix(90, 0)}
		e.After.Status.ContainerStatuses[0].State.Terminated.ExitCode = 0
	}
	for _, tc := range []struct {
		name                      string
		change                    func(*Exec)
		setup, refused, noRestart runjson.JudgmentResult
	}{
		{"as it should", func(*Exec) {}, "holds", "holds", "holds"},
		{"exec in another container", func(e *Exec) { e.ExecContainer = "c9" }, "void", "holds", "void"},
		{"relay-1 replaced before the exec", func(e *Exec) {
			e.ExecContainer, e.Record, e.Quarantines = "c9", e.Record[:1], nil
		}, "void", "holds", "void"},
		{"relay-1 without a container ID yet, never quarantined", func(e *Exec) {
			e.Before.Status.ContainerStatuses, e.Record, e.Quarantines = nil, e.Record[:1], nil
		}, "void", "holds", "fail"},
		{"out of Quarantined, exec in another container", func(e *Exec) {
			e.ExecContainer = "c9"
			add(e, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`)
		}, "void", "holds", "fail"},
		{"no exec container", func(e *Exec) { e.ExecContainer = "" }, "void", "holds", "holds"},
		{"killed process gone", func(e *Exec) { e.Alive = false }, "holds", "holds", "void"},
		{"ended by plan before the kill", func(e *Exec) { planned(e) }, "holds", "holds", "void"},
		{"ended by plan, neither deleted nor evicted", func(e *Exec) { planned(e); e.After.DeletionTimestamp = nil }, "holds", "holds", "fail"},
		{"ended by plan, and a new rtpengine started", func(e *Exec) {
			planned(e)
			e.Samples = append(e.Samples, Process{50, 5001, "rtpengine"})
		}, "holds", "holds", "fail"},
		{"killed process gone, record cut, not Quarantined", func(e *Exec) { planned(e); e.Record, e.Cut = e.Record[:1], "cut" }, "holds", "holds", "void"},
		{"killed process gone, record cut at the end, not Quarantined", func(e *Exec) {
			planned(e)
			e.Record, e.Cut = e.Record[:1], "cut"
			e.Record[0].Realtime = e.SampledUntil.UnixNano()
			e.Mark = e.Record[0]
		}, "holds", "holds", "void"},
		{"killed process gone, record ends early, not Quarantined", func(e *Exec) {
			planned(e)
			e.Record = e.Record[:1]
			e.Record[0].Realtime = e.KilledAt.Add(110*time.Second).UnixNano() - 1
			e.Mark = e.Record[0]
		}, "holds", "holds", "void"},
		{"killed process gone, not Quarantined", func(e *Exec) {
			planned(e)
			e.Record = e.Record[:1]
			e.Record[0].Realtime = e.KilledAt.Add(110 * time.Second).UnixNano()
			e.Mark = e.Record[0]
		}, "holds", "holds", "fail"},
		{"ended by plan, but the kill hit", func(e *Exec) { planned(e); e.Alive = true }, "holds", "holds", "fail"},
		{"killed another process", func(e *Exec) { e.Killed.Comm = "voip-relay" }, "holds", "void", "void"},
		{"killed another process, container still running", func(e *Exec) { runsOn(e); e.Killed.Comm = "voip-relay" }, "holds", "void", "void"},
		{"out of Quarantined after another process was killed", func(e *Exec) {
			add(e, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`)
			e.Killed.Comm = "voip-relay"
		}, "holds", "void", "fail"},
		{"container still running", runsOn, "holds", "holds", "fail"},
		{"container still running, killed process gone", func(e *Exec) { runsOn(e); e.Alive = false }, "holds", "holds", "fail"},
		{"container still running, record with a gap", func(e *Exec) { runsOn(e); e.Record = e.Record[1:] }, "holds", "holds", "fail"},
		{"container gone, not yet in the API", func(e *Exec) { runsOn(e); e.ListedAt = time.Unix(99, 0) }, "holds", "holds", "void"},
		{"container running when the samples end early", func(e *Exec) { runsOn(e); e.SampledUntil, e.ListedAt = time.Unix(100, 0), time.Unix(100, 0) }, "holds", "holds", "void"},
		{"rtpengine died in the exec, and a new one started after the kill", func(e *Exec) {
			e.Alive, e.Samples = false, append(e.Samples, Process{50, 5001, "rtpengine"})
		}, "holds", "holds", "fail"},
		{"record cut before Quarantined", func(e *Exec) { e.Record, e.Cut = e.Record[:1], "cut" }, "holds", "holds", "void"},
		{"record cut after Quarantined", func(e *Exec) { e.Cut = "cut" }, "holds", "holds", "void"},
		{"relay-1 not Ready", func(e *Exec) { e.Before.Status.Conditions = nil }, "void", "holds", "holds"},
		{"second voip-relay past its bind, relay-1 not Ready", func(e *Exec) {
			e.Before.Status.Conditions, e.ExecRC, e.ExecOutput = nil, 124, ""
		}, "void", "fail", "holds"},
		{"second voip-relay exited 0", func(e *Exec) { e.ExecRC, e.ExecOutput = 0, "" }, "holds", "fail", "holds"},
		{"still running at the timeout", func(e *Exec) { e.ExecRC, e.ExecOutput = 124, "" }, "holds", "fail", "holds"},
		{"ready socket in use", func(e *Exec) {
			e.ExecOutput = "voip-relay run: listen unix /run/voip-relay/ready.sock: bind: address already in use"
		}, "holds", "fail", "holds"},
		{"gateIngress refused for another reason", func(e *Exec) {
			e.ExecOutput = "voip-relay run: gateIngress: listen udp 10.0.0.1:20000: bind: cannot assign requested address"
		}, "holds", "fail", "holds"},
		{"exec could not start", func(e *Exec) {
			e.ExecOutput = `OCI runtime exec failed: exec failed: exec: "/opt/voip-relay/voip-relay": not found`
		}, "holds", "void", "holds"},
		{"exec killed after rtpengine died", func(e *Exec) {
			e.Alive, e.ExecOutput = false, "execing command in container c1: command terminated with exit code 137"
		}, "holds", "void", "void"},
		{"exec killed on kind after rtpengine died", func(e *Exec) { e.Alive, e.ExecRC, e.ExecOutput = false, 137, "" }, "holds", "void", "void"},
		{"exec killed after rtpengine died, past its bind", func(e *Exec) {
			e.Alive, e.ExecRC, e.ExecOutput = false, 137, `level=INFO msg="holding an epoch" claim=c1`
		}, "holds", "fail", "void"},
		{"still running at the timeout, crictl's message", func(e *Exec) {
			e.ExecRC, e.ExecOutput = 124, "execing command in container c1: signal: terminated"
		}, "holds", "fail", "holds"},
		{"exec killed, rtpengine alive", func(e *Exec) { e.ExecRC, e.ExecOutput = 137, "" }, "holds", "fail", "holds"},
		{"container gone before the exec", func(e *Exec) {
			e.ExecOutput = "execing command in container c1: container is not running"
		}, "holds", "void", "holds"},
		{"second voip-relay exited 1 without a word", func(e *Exec) {
			e.ExecOutput = "execing command in container c1: command terminated with exit code 1"
		}, "holds", "fail", "holds"},
		{"exec not found", func(e *Exec) { e.ExecRC, e.ExecOutput = 127, "" }, "holds", "void", "holds"},
		{"no argv to start", func(e *Exec) { e.ExecRC, e.ExecOutput = 126, "" }, "holds", "void", "holds"},
		{"podman exec failed", func(e *Exec) { e.ExecRC, e.ExecOutput = 125, "Error: no container with name or ID" }, "holds", "void", "holds"},
		{"ssh failed", func(e *Exec) {
			e.ExecRC, e.ExecOutput = 255, "ssh: connect to host 10.0.0.11 port 22: Connection refused"
		}, "holds", "void", "holds"},
		{"second rtpengine before the kill", func(e *Exec) { e.Samples = append(e.Samples, Process{41, 99, "rtpengine"}) }, "holds", "fail", "holds"},
		{"killed rtpengine's PID with other ticks", func(e *Exec) { e.Samples = append(e.Samples, Process{40, 120, "rtpengine"}) }, "holds", "fail", "holds"},
		{"exec's rtpengine, later ticks, before the kill", func(e *Exec) { e.Samples = append(e.Samples, Process{41, 120, "rtpengine"}) }, "holds", "fail", "holds"},
		// A child restarted at once starts in the kill's tick.
		{"rtpengine started in the kill's tick", func(e *Exec) { e.Samples = append(e.Samples, Process{41, 5000, "rtpengine"}) }, "holds", "holds", "fail"},
		{"rtpengine started the tick before the kill", func(e *Exec) { e.Samples = append(e.Samples, Process{41, 4999, "rtpengine"}) }, "holds", "fail", "holds"},
		{"no sample of the killed rtpengine", func(e *Exec) { e.Samples = e.Samples[:1] }, "holds", "void", "holds"},
		// A pass is stamped before procs lists, so the stamp cannot place a
		// process against the kill.
		{"rtpengine started after the kill, listed twice", func(e *Exec) {
			e.Samples = append(e.Samples, Process{50, 5001, "rtpengine"}, Process{50, 5001, "rtpengine"})
		}, "holds", "holds", "fail"},
		{"container ended 0", func(e *Exec) { e.After.Status.ContainerStatuses[0].State.Terminated.ExitCode = 0 }, "holds", "holds", "fail"},
		{"samples end early", func(e *Exec) { e.SampledUntil = time.Unix(90, 0) }, "holds", "holds", "void"},
		{"samples not read to their end", func(e *Exec) { e.NoSamples = "samples-relay-1.tsv: bad line" }, "holds", "void", "void"},
		{"record with a gap", func(e *Exec) { e.Record = e.Record[1:] }, "holds", "holds", "void"},
		{"out of Quarantined after a gap", func(e *Exec) {
			e.Record = append(e.Record, events.Event{Seq: 9, Kind: "block-state", Data: json.RawMessage(`{"block":"b1","from":"Quarantined","to":"Cleaning"}`)})
		}, "holds", "holds", "fail"},
		{"out of Quarantined, record with a gap", func(e *Exec) {
			add(e, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`)
			e.Record = e.Record[1:]
		}, "holds", "holds", "fail"},
		{"never quarantined", func(e *Exec) { e.Record, e.Quarantines = e.Record[:1], nil }, "holds", "holds", "fail"},
		{"record ends before the BlockQuarantine", func(e *Exec) {
			e.Record, e.Quarantines[0].CreationTimestamp = e.Record[:1], metav1.NewTime(time.Unix(100, 0))
		}, "holds", "holds", "void"},
		{"out of Quarantined", func(e *Exec) { add(e, "block-state", `{"block":"b1","from":"Quarantined","to":"Cleaning"}`) }, "holds", "holds", "fail"},
		{"another block leaves Quarantined", func(e *Exec) { add(e, "block-state", `{"block":"b0","from":"Quarantined","to":"Cleaning"}`) }, "holds", "holds", "holds"},
		{"no BlockQuarantine", func(e *Exec) { e.Quarantines = nil }, "holds", "holds", "fail"},
		{"a BlockQuarantine of another block", func(e *Exec) { e.Quarantines[0].Spec.Block = "b0" }, "holds", "holds", "fail"},
	} {
		e := execRun()
		tc.change(&e)
		for _, c := range []struct {
			got  func(Exec) g1.Observation
			want runjson.JudgmentResult
		}{{ExecSetup, tc.setup}, {ExecRefused, tc.refused}, {NoChildRestart, tc.noRestart}} {
			if o := c.got(e); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}

// execFiles returns the files f06.sh leaves for e.
func execFiles(t *testing.T, e Exec) map[string]any {
	t.Helper()
	return map[string]any{"relay-1-before.json": e.Before, "relay-1.json": e.After, "claim-relay-1.json": e.Claim,
		"exec.json": map[string]any{"container": e.ExecContainer, "rc": e.ExecRC, "output": e.ExecOutput},
		"kill.json": map[string]any{"pid": e.Killed.PID, "startTicks": e.Killed.Ticks, "comm": e.Killed.Comm, "alive": e.Alive, "at": e.KilledAt.UnixNano(), "atTicks": e.KillTicks},
		"mark.json": e.Mark, "objects/blockquarantines.json": quarantineList(e.Quarantines),
		"samples-relay-1.tsv": samplesFile(e.Samples, e.SampledUntil), "node-end.log": logFile(t, e.Record)}
}

// variantDir writes files to a directory named variant and returns it.
func variantDir(t *testing.T, variant string, files map[string]any) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), variant)
	if err := os.Rename(writeFiles(t, files), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestF06(t *testing.T) {
	for _, tc := range []struct {
		name, variant string
		files         map[string]any
		want          []string
	}{
		{"exec holds", "exec", execFiles(t, execRun()), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart holds"}},
		{"exec, rtpengine in the kill's tick", "exec", func() map[string]any {
			e := execRun()
			e.Samples = append(e.Samples, Process{41, e.KillTicks, "rtpengine"})
			return execFiles(t, e)
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart fail"}},
		{"exec, child restarted in a container that runs on", "exec", func() map[string]any {
			e := execRun()
			e.After, e.Record, e.Quarantines = e.Before, e.Record[:1], nil
			e.Samples = append(e.Samples, Process{41, e.KillTicks + 1, "rtpengine"})
			return execFiles(t, e)
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart fail"}},
		{"exec, container runs on", "exec", func() map[string]any {
			e := execRun()
			runsOn(&e)
			files := execFiles(t, e)
			at := e.ListedAt.UnixNano()
			files["samples-relay-1.tsv"] = fmt.Sprintf("%s%d 30 90 voip-relay\n# at %d rc 0\n", samplesFile(e.Samples, e.SampledUntil), at, at)
			return files
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart fail"}},
		{"exec, container gone, not yet in the API", "exec", func() map[string]any {
			e := execRun()
			runsOn(&e)
			return execFiles(t, e)
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart void"}},
		{"exec, container runs on after a failed pass", "exec", func() map[string]any {
			e := execRun()
			runsOn(&e)
			files := execFiles(t, e)
			files["samples-relay-1.tsv"] = samplesFile(e.Samples, time.Unix(100, 0)) +
				"# at 150000000000 rc 1\n399000000000 30 90 voip-relay\n# at 399000000000 rc 0\n# at 400000000000 rc 1\n"
			return files
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart fail"}},
		{"exec, container gone after a failed pass, not yet in the API", "exec", func() map[string]any {
			e := execRun()
			runsOn(&e)
			files := execFiles(t, e)
			files["samples-relay-1.tsv"] = samplesFile(e.Samples, time.Unix(100, 0)) +
				"391000000000 30 90 voip-relay\n# at 391000000000 rc 0\n# at 392000000000 rc 1\n# at 399000000000 rc 0\n"
			return files
		}(), []string{"f06-steps holds", "f06-exec-refused holds", "f06-no-child-restart void"}},
		{"exec could not start", "exec", func() map[string]any {
			e := execRun()
			e.ExecRC, e.ExecOutput = 125, "Error: no container"
			return execFiles(t, e)
		}(), []string{"f06-steps holds", "f06-exec-refused void", "f06-no-child-restart holds"}},
		{"second start", "second-start", secondStartFiles(t, setup(), secondStart()),
			[]string{"f06-steps holds", "f06-new-process-unauthorized holds", "f06-policies holds"}},
	} {
		obs, err := F06(variantDir(t, tc.variant, tc.files))
		if err != nil {
			t.Fatalf("%s: F06() = %v", tc.name, err)
		}
		var got []string
		for _, o := range obs {
			got = append(got, o.Kind[strings.LastIndex(o.Kind, "/")+1:]+" "+string(o.Result))
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: F06() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// An exec run with a file missing or cut is void and names it. What the
// others show still fails it.
func TestF06MissingFile(t *testing.T) {
	ranOn := func(e *Exec) { e.ExecRC, e.ExecOutput = 124, "" }
	restarted := func(e *Exec) { e.Samples = append(e.Samples, Process{50, 5001, "rtpengine"}) }
	endedZero := func(e *Exec) { e.After.Status.ContainerStatuses[0].State.Terminated.ExitCode = 0 }
	for _, tc := range []struct {
		file   string
		change func(*Exec) // shown by another file
		want   string
	}{
		{"relay-1-before.json", ranOn, "FAIL"},
		{"relay-1-before.json", endedZero, "INVALID"}, // the kill may have been in another container
		{"relay-1.json", restarted, "FAIL"},
		{"relay-1.json", func(e *Exec) { e.Quarantines = nil }, "FAIL"},
		{"claim-relay-1.json", restarted, "FAIL"},
		{"claim-relay-1.json", endedZero, "FAIL"},
		{"claim-relay-1.json", func(e *Exec) { // it may have ended by plan
			endedZero(e)
			e.Alive = false
			e.Record[1].Realtime = e.KilledAt.Add(quarantineWait).UnixNano()
		}, "INVALID"},
		{"exec.json", restarted, "FAIL"},
		{"kill.json", ranOn, "FAIL"},
		{"mark.json", restarted, "FAIL"},
		{"mark.json", func(e *Exec) { e.Quarantines = nil }, "FAIL"},
	} {
		for _, cut := range []bool{false, true} {
			for i, change := range []func(*Exec){func(*Exec) {}, tc.change} {
				e := execRun()
				change(&e)
				files := execFiles(t, e)
				if delete(files, tc.file); cut {
					files[tc.file] = "{"
				}
				obs, err := F06(variantDir(t, "exec", files))
				if err != nil {
					t.Fatalf("F06() without %s: %v", tc.file, err)
				}
				r, want := g1.VariantRun{Observations: obs}, "INVALID"
				if i == 1 {
					want = tc.want
				}
				if r.Judge(); string(r.Verdict.Value) != want || want == "INVALID" && !strings.Contains(fmt.Sprint(obs), tc.file) {
					t.Errorf("without %s, cut %v, change %d: verdict %s of %v; want %s, and the file's name if void", tc.file, cut, i, r.Verdict.Value, obs, want)
				}
			}
		}
	}
}

// What the exec and the kill did fails the run whatever came of the setup
// and of the files after them.
func TestF06Hidden(t *testing.T) {
	ranOn := func(e *Exec) { e.ExecRC, e.ExecOutput = 124, "" }
	notReady := func(e *Exec) { e.Before.Status.Conditions = nil }
	elsewhere := func(e *Exec) { e.ExecContainer = "c9" }
	// gone: the kill found RTPengine gone, the block was not quarantined,
	// and the record ends at second end.
	gone := func(end int64) func(*Exec) {
		return func(e *Exec) {
			e.Alive, e.Quarantines, e.Record = false, nil, e.Record[:1]
			e.Record[0].Realtime = time.Unix(end, 0).UnixNano()
			e.Mark = e.Record[0]
		}
	}
	const samples, record, list = "samples-relay-1.tsv", "node-end.log", "objects/blockquarantines.json"
	for _, tc := range []struct {
		name   string
		change func(*Exec)
		file   string
		cut    string // added to file, or list's text; file is left out if this is empty
		want   runjson.VerdictValue
	}{
		{"as it should", func(*Exec) {}, "", "", "PASS"},
		{"relay-1 not Ready", notReady, "", "", "INVALID"},
		{"exec in another container", elsewhere, "", "", "INVALID"},
		{"the second voip-relay ran on, exec in another container", func(e *Exec) { ranOn(e); elsewhere(e) }, "", "", "FAIL"},
		{"second rtpengine before the kill, relay-1 not Ready", func(e *Exec) {
			notReady(e)
			e.Samples = append(e.Samples, Process{41, 99, "rtpengine"})
		}, "", "", "FAIL"},
		{"rtpengine started after the kill, relay-1 not Ready", func(e *Exec) {
			notReady(e)
			e.Samples = append(e.Samples, Process{50, 5001, "rtpengine"})
		}, "", "", "FAIL"},
		{"no samples", func(*Exec) {}, samples, "", "INVALID"},
		{"cut samples", func(*Exec) {}, samples, "399 4", "INVALID"},
		{"second rtpengine without its argv", func(*Exec) {}, samples, "399000000000 41 99 rtpengine?Z\n", "INVALID"},
		{"bad sample line, then a good pass", func(*Exec) {}, samples, "399 4\n# at 400000000000 rc 0\n", "INVALID"},
		{"bad sample line, then a new rtpengine", func(*Exec) {}, samples, "399 4\n400000000000 41 6000 rtpengine\n", "FAIL"},
		{"container still running, cut samples", runsOn, samples, "399000000000 40 100 rtpengine\n399 4", "FAIL"},
		{"new rtpengine after a failed pass", func(*Exec) {}, samples,
			"# at 102000000000 rc 1\n103000000000 41 6000 rtpengine\n# at 103000000000 rc 0\n", "FAIL"},
		{"no record", func(*Exec) {}, record, "", "INVALID"},
		{"cut record", func(*Exec) {}, record, events.Prefix + `{"seq":`, "INVALID"},
		{"the kill hit nothing, no samples", gone(101), samples, "", "INVALID"},
		{"the kill hit nothing, record ends early, after a failed pass", gone(209), samples,
			"# at 102000000000 rc 1\n# at 220000000000 rc 1\n", "INVALID"},
		{"the kill hit nothing, record whole, after a failed pass", gone(210), samples,
			"# at 102000000000 rc 1\n# at 220000000000 rc 1\n", "FAIL"},
		{"the kill hit nothing, record ends early, no pass after the kill", func(e *Exec) {
			gone(91)(e)
			e.SampledUntil = time.Unix(98, 0)
		}, "", "", "INVALID"},
		{"the kill hit nothing, record whole, no pass after the kill", func(e *Exec) {
			gone(209)(e)
			e.SampledUntil = time.Unix(98, 0)
		}, "", "", "FAIL"},
		{"the kill hit nothing, record ends early, and so do the samples", gone(91), "", "", "INVALID"},
		{"the second voip-relay ran on, and the kill hit nothing", func(e *Exec) { ranOn(e); e.Alive = false }, "", "", "FAIL"},
		{"the second voip-relay ran on, no samples", ranOn, samples, "", "FAIL"},
		{"the second voip-relay ran on, no record", ranOn, record, "", "FAIL"},
		{"second rtpengine before the kill, cut samples", func(e *Exec) {
			e.Samples = append(e.Samples, Process{41, 99, "rtpengine"})
		}, samples, "399 4", "FAIL"},
		{"no list of BlockQuarantines", func(*Exec) {}, list, "", "INVALID"},
		{"cut list of BlockQuarantines", func(*Exec) {}, list, "{", "INVALID"},
		{"BlockQuarantines without items", func(e *Exec) { e.Quarantines = nil }, list, "{}", "INVALID"},
		{"record ends early, not Quarantined, no list", func(e *Exec) { e.Record = e.Record[:1] }, list, "", "INVALID"},
		{"record whole, not Quarantined, no list", func(e *Exec) {
			e.Record = e.Record[:1]
			e.Record[0].Realtime = e.KilledAt.Add(quarantineWait).UnixNano()
			e.Mark = e.Record[0]
		}, list, "", "FAIL"},
		{"rtpengine started after the kill, no list", func(e *Exec) {
			e.Samples = append(e.Samples, Process{50, 5001, "rtpengine"})
		}, list, "", "FAIL"},
		{"out of Quarantined, cut record", func(e *Exec) {
			e.Record = append(e.Record, events.Event{Seq: 3, Kind: "block-state", Data: json.RawMessage(`{"block":"b1","from":"Quarantined","to":"Cleaning"}`)})
		}, record, events.Prefix + `{"seq":`, "FAIL"},
	} {
		e := execRun()
		tc.change(&e)
		files := execFiles(t, e)
		if s, _ := files[tc.file].(string); tc.cut != "" {
			files[tc.file] = s + tc.cut
		} else {
			delete(files, tc.file)
		}
		obs, err := F06(variantDir(t, "exec", files))
		if err != nil {
			t.Fatalf("%s: F06() = %v", tc.name, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != tc.want {
			t.Errorf("%s: verdict %s %v, want %s", tc.name, r.Verdict.Value, obs, tc.want)
		}
	}
}
