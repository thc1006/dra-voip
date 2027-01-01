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
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// controlRun is what a case of control.sh left in its directory.
type controlRun struct {
	files    map[string]any // bytes, or an object to write as JSON
	record   []events.Event // of node w1
	journals map[string][]journal.Record
	drained  map[string]string // when the relay logged its drain complete, by case
	logged   map[string]string // lines the relay logged before that
	calls    map[string]placedCall
}

// placedCall is a call that started at 12:00:00, unless its caller's
// invite says otherwise, through the relay at ip.
type placedCall struct {
	g0a.Call
	id, ip         string
	port           int
	seconds, gap   int    // of the callee's recording; gap -1 for none
	cut            int    // ms that both recordings end before seconds
	mute           int    // ms at the end of the callee's recording that are silent
	invite         string // the time
	caller, callee string // more SIP in their logs
}

func request(dir, method, id, hms string) string {
	return sipAt(hms, logged(dir, method+" sip:ua-b@10.89.0.222 SIP/2.0", id, "3 "+method, "", 0))
}

// offers is the journal of a relay that answered an offer for each call.
func offers(ids ...string) []journal.Record {
	var rs []journal.Record
	for _, id := range ids {
		rs = append(rs, journal.Record{Kind: journal.Request, ID: "k" + id, CallID: id}, journal.Record{Kind: journal.Reply, ID: "k" + id, CallID: id, Result: "ok"})
	}
	return rs
}

// controlled is the run of case name whose relay re-1, on block b0 of node
// w1, carried the call of c for seconds and went to Draining at drainAt.
func controlled(name string, c g0a.Call, seconds int) controlRun {
	block := func(name, ip string, first int64) v1alpha1.BlockEntry {
		return v1alpha1.BlockEntry{Name: name, AdvertisedIP: ip, MediaFirst: first, MediaLast: first + 255}
	}
	eo := func(ip string, b v1alpha1.BlockEntry) v1alpha1.EndpointOwnership {
		return v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "demo." + ip}, Spec: v1alpha1.EndpointOwnershipSpec{Blocks: []v1alpha1.BlockEntry{b}}}
	}
	re := epochOf("re-1", "u1", "e1", "Ended")
	re.Spec.Node, re.Status.Node.EndReason = "w1", "PlannedEnd"
	return controlRun{
		files: map[string]any{
			"endpointownerships.json":      v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{eo("10.89.0.3", block("b0", "10.89.0.3", 1024)), eo("10.89.0.4", block("b2", "10.89.0.4", 2000))}},
			"blockquarantines.json":        quarantineList(nil),
			"relayepochs-watch.json":       watchOf("Registrable", "Draining", "DrainComplete", "Ended"),
			name + "/relayepoch.json":      re,
			"summary/node-w2-events.jsonl": []byte(`{"kind": "epoch-ready"}` + "\n"),
		},
		record: []events.Event{readyOf("u1", "e1", "b0"), at(moved("b0", "Serving", "Draining"), 0), at(moved("b0", "Draining", "Cleaning"), 60*time.Second),
			at(moved("b0", "Cleaning", "Cooling"), 61*time.Second), at(moved("b0", "Cooling", "Available"), 91*time.Second)},
		journals: map[string][]journal.Record{name: offers("c1")},
		drained:  map[string]string{name: "12:01:05"},
		calls:    map[string]placedCall{name + "/call": {Call: c, id: "c1", ip: "10.89.0.3", port: 1100, seconds: seconds, gap: -1, invite: "12:00:00"}},
	}
}

// write lays r out in a new directory as control.sh does.
func (r controlRun) write(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	file := func(name string, v any) {
		t.Helper()
		b, ok := v.([]byte)
		if !ok {
			var err error
			b, err = json.Marshal(v)
			must(err)
		}
		must(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		must(os.WriteFile(filepath.Join(dir, name), b, 0o644))
	}
	var lines bytes.Buffer
	for _, e := range r.record {
		must(json.NewEncoder(&lines).Encode(e))
	}
	file("summary/node-w1-events.jsonl", lines.Bytes())
	for name, rs := range r.journals {
		path := filepath.Join(dir, name)
		if filepath.Ext(name) == "" {
			path = filepath.Join(path, "ng.journal")
		}
		must(os.MkdirAll(filepath.Dir(path), 0o755))
		j, err := journal.Create(path, 1<<16)
		must(err)
		must(j.Reserve(len(rs)))
		for _, rec := range rs {
			must(j.Append(rec))
		}
		if at := r.drained[name]; at != "" {
			epoch := r.files[name+"/relayepoch.json"].(v1alpha1.RelayEpoch).Spec.Epoch
			seal, err := j.Seal(epoch)
			must(err)
			file(name+"/relay.log", fmt.Appendf(nil, "%stime=2026-12-17T%s.000Z level=INFO msg=drained epoch=%s seq=%d\n", r.logged[name], at, epoch, seal.Seq))
		}
		must(j.Close())
		must(os.Truncate(path, journal.Size))
	}
	for name, c := range r.calls {
		in := "INVITE sip:ua-b@10.89.0.222 SIP/2.0"
		caller := started + sipAt(c.invite, logged("TX", in, c.id, "2 INVITE", "10.89.0.221", 4000)) + logged("RX", "SIP/2.0 200 OK", c.id, "2 INVITE", c.ip, c.port) + c.caller
		callee := started + logged("RX", in, c.id, "5 INVITE", c.ip, c.port+2) + c.callee
		file(name+"/"+c.Caller+"/out/pjsua.log", []byte(caller))
		file(name+"/"+c.Callee+"/out/pjsua.log", []byte(callee))
		n := c.seconds*8000 - c.cut*8
		must(wav.Write(filepath.Join(dir, name, c.Caller, "out/rec.wav"), 8000, recording(t, topology.G0a(), c.Callee, c.seconds, -1)[:n]))
		heard := recording(t, topology.G0a(), c.Caller, c.seconds, c.gap)[:n]
		clear(heard[n-c.mute*8:])
		must(wav.Write(filepath.Join(dir, name, c.Callee, "out/rec.wav"), 8000, heard))
	}
	for name, v := range r.files {
		file(name, v)
	}
	return dir
}

// controlCase is a run that a change made of a passing one; each of want
// is in the error, and there is none for a run that passes.
type controlCase struct {
	name   string
	change func(*controlRun)
	want   []string
}

func judgeRuns(t *testing.T, judge func(string) error, passing func() controlRun, cases []controlCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := passing()
			r.files = maps.Clone(r.files)
			tc.change(&r)
			err := judge(r.write(t))
			if len(tc.want) == 0 && err != nil {
				t.Fatalf("error %v; want none", err)
			}
			for _, w := range tc.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("error %v; want it to say %q", err, w)
				}
			}
		})
	}
}

// change changes the call name of r.
func (r *controlRun) change(name string, f func(*placedCall)) {
	c := r.calls[name]
	f(&c)
	r.calls[name] = c
}

func TestDrainSigterm(t *testing.T) {
	passing := func() controlRun {
		r := controlled("drain-sigterm", SigtermCall, 60)
		r.change("drain-sigterm/call", func(c *placedCall) { c.caller = request("TX", "BYE", "c1", "12:01:00") })
		other := epochOf("re-2", "u2", "e2", "Registrable")
		other.Spec.Node, other.Spec.Block = "w2", "b2"
		r.files["drain-sigterm/other/relayepoch.json"] = other
		r.journals["drain-sigterm/other"] = offers("c2")
		r.calls["drain-sigterm/call-b"] = placedCall{Call: NewCall, id: "c2", ip: "10.89.0.4", port: 2100, seconds: 10, gap: -1, invite: "12:00:20"}
		return r
	}
	judgeRuns(t, DrainSigterm, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"no quarantine list", noQuarantineList, []string{"setup: blockquarantines.json has no items"}},
		{"a gap in the call's media", func(r *controlRun) { r.change("drain-sigterm/call", func(c *placedCall) { c.gap = 30 }) }, []string{"ua-b does not hear ua-a"}},
		{"the call ended early", func(r *controlRun) { r.change("drain-sigterm/call", func(c *placedCall) { c.seconds = 20 }) }, []string{"recorded 20s of a 1m0s call"}},
		{"the new call on the draining relay", func(r *controlRun) {
			r.journals["drain-sigterm"], r.journals["drain-sigterm/other"] = offers("c1", "c2"), nil
		}, []string{`the journal has calls ["c2"] besides c1`, "no request of call c2"}},
		{"the callee's SDP outside the block", func(r *controlRun) {
			r.change("drain-sigterm/call", func(c *placedCall) { c.port = 1278 })
		}, []string{"ua-b"}},
		{"never Draining", func(r *controlRun) { r.record = r.record[:1] }, []string{"never went to Draining"}},
		{"killed", func(r *controlRun) {
			re := r.files["drain-sigterm/relayepoch.json"].(v1alpha1.RelayEpoch)
			re.Status.Node.EndReason = "UnplannedEnd"
			r.files["drain-sigterm/relayepoch.json"] = re
		}, []string{"UnplannedEnd"}},
		{"journal not sealed", func(r *controlRun) { r.drained = nil; r.files["drain-sigterm/relay.log"] = []byte("x\n") }, []string{"seal"}},
		{"cleaned before the drain complete", func(r *controlRun) { r.drained["drain-sigterm"] = "12:01:15" }, []string{"not after the drain complete"}},
		{"the epoch not Ended", func(r *controlRun) {
			r.files["relayepochs-watch.json"] = watchOf("Registrable", "Draining", "DrainComplete")
		}, []string{"want Ended last"}},
		{"no drain complete in the log", func(r *controlRun) { r.files["drain-sigterm/relay.log"] = []byte("x\n") },
			[]string{"setup: the relay's log has no drain complete of epoch e1"}},
		{"no journal", func(r *controlRun) { delete(r.journals, "drain-sigterm") }, []string{"setup: "}},
		{"no log of the caller", func(r *controlRun) { r.files["drain-sigterm/call/ua-a/out/pjsua.log"] = []byte{} }, []string{"INVITE"}},
	})
}

func TestEndCalls(t *testing.T) {
	passing := func() controlRun {
		r := controlled("end-calls", LongCall, 22)
		r.files["end-calls/end-calls.txt"] = fmt.Append(nil, drainAt.Add(10*time.Second).UnixNano())
		r.change("end-calls/call", func(c *placedCall) {
			c.caller, c.callee = request("RX", "BYE", "c1", "12:00:21"), request("RX", "BYE", "c1", "12:00:21")
		})
		return r
	}
	// late asks end-calls 20.6 s into recordings of 21 s less cut ms.
	late := func(cut, gap int) func(*controlRun) {
		return func(r *controlRun) {
			r.files["end-calls/end-calls.txt"] = fmt.Append(nil, drainAt.Add(10600*time.Millisecond).UnixNano())
			r.change("end-calls/call", func(c *placedCall) { c.seconds, c.cut, c.gap = 21, cut, gap })
		}
	}
	judgeRuns(t, EndCalls, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"recordings that end 0.1 s after end-calls", late(300, -1), nil},
		{"recordings that end 0.1 s before end-calls", late(500, -1), []string{"ua-a does not hear ua-b until 12:00:20: the recording ends at 12:00:20", "ua-b does not hear ua-a"}},
		{"silence in the last whole second before end-calls", late(300, 19), []string{"ua-b does not hear ua-a until 12:00:20: more than 15 frames of 20 ms under a quarter of the tone from 12:00:19.020"}},
		{"silence from 1.3 s before end-calls", func(r *controlRun) {
			r.files["end-calls/end-calls.txt"] = fmt.Append(nil, drainAt.Add(10990*time.Millisecond).UnixNano())
			r.change("end-calls/call", func(c *placedCall) { c.mute = 2310 })
		}, []string{"ua-b does not hear ua-a until 12:00:20: second 19 of the recording, 12:00:19"}},
		{"the drain ended the call", func(r *controlRun) {
			r.change("end-calls/call", func(c *placedCall) { c.caller, c.seconds = request("RX", "BYE", "c1", "12:00:12"), 12 })
		}, []string{"ua-a got its BYE at 12:00:12", "ua-b does not hear ua-a until 12:00:20: the recording ends at 12:00:12"}},
		{"a recording that ends before end-calls", func(r *controlRun) { r.change("end-calls/call", func(c *placedCall) { c.seconds = 17 }) },
			[]string{"ua-b does not hear ua-a until 12:00:20: the recording ends at 12:00:17"}},
		{"a call placed during the drain", func(r *controlRun) { r.record[1] = at(moved("b0", "Serving", "Draining"), -20*time.Second) },
			[]string{"ua-b does not hear ua-a until 12:00:20: the recording starts at 12:00:00, not 5s before the drain at 11:59:50"}},
		{"ua-a hung up", func(r *controlRun) {
			r.change("end-calls/call", func(c *placedCall) { c.caller = request("TX", "BYE", "c1", "12:00:21") })
		}, []string{"ua-a sent a BYE at 12:00:21", "ua-a got its BYE"}},
		{"ua-b got none", func(r *controlRun) { r.change("end-calls/call", func(c *placedCall) { c.callee = "" }) }, []string{"ua-b got its BYE", "no BYE got"}},
		{"asked right after the drain began", func(r *controlRun) {
			r.files["end-calls/end-calls.txt"] = fmt.Append(nil, drainAt.Add(4*time.Second).UnixNano())
		}, []string{"setup: ", "not 5s before end-calls"}},
		{"no time", func(r *controlRun) { r.files["end-calls/end-calls.txt"] = []byte{} }, []string{"setup: "}},
		{"quarantined", func(r *controlRun) {
			r.record = append(r.record[:2], at(moved("b0", "Draining", "Quarantined"), 20*time.Second))
		}, []string{"Quarantined"}},
	})
}

// noQuarantineList leaves the run a list of BlockQuarantines without items.
func noQuarantineList(r *controlRun) { r.files["blockquarantines.json"] = []byte("{}") }

// stoppedAt is relay-3's Pod, whose relay container ended at at.
func stoppedAt(at time.Time) corev1.Pod {
	return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "relay-3", UID: "p1"}, Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
		Name: "relay", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(at)}}}}}}
}

// forcedRun is the run of case name whose relay was forced to stop 2.5 s
// after drainAt.
func forcedRun(name string) controlRun {
	r := controlled(name, ForcedCall, 60)
	re := r.files[name+"/relayepoch.json"].(v1alpha1.RelayEpoch)
	re.Status.Node.EndReason, re.Spec.PodUID = "ForcedStop", "p1"
	r.files[name+"/relayepoch.json"] = re
	r.files["blockquarantines.json"] = v1alpha1.BlockQuarantineList{TypeMeta: metav1.TypeMeta{Kind: "List"}, Items: []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b0", Node: "w1", Reason: "ForcedStop"}}}}
	r.files[name+"/pod.json"] = stoppedAt(drainAt.Add(3 * time.Second))
	r.record = append(r.record[:2], at(moved("b0", "Draining", "Quarantined"), 2500*time.Millisecond))
	r.change(name+"/call", func(c *placedCall) {
		c.caller, c.callee = request("TX", "BYE", "c1", "12:01:00"), request("RX", "BYE", "c1", "12:01:00")
	})
	return r
}

func TestForceStop(t *testing.T) {
	passing := func() controlRun { return forcedRun("force-stop") }
	judgeRuns(t, ForceStop, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"ended in the second of the quarantine", func(r *controlRun) { r.files["force-stop/pod.json"] = stoppedAt(drainAt.Add(2 * time.Second)) }, nil},
		{"ended before the quarantine", func(r *controlRun) { r.files["force-stop/pod.json"] = stoppedAt(drainAt.Add(time.Second)) }, []string{"ended at 12:00:11, before its block was quarantined at 12:00:12"}},
		{"still running", func(r *controlRun) {
			r.files["force-stop/pod.json"] = corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "p1"}}
		}, []string{"did not end"}},
		{"another Pod", func(r *controlRun) { r.files["force-stop/pod.json"] = corev1.Pod{} }, []string{`setup: pod.json is of Pod UID ""`}},
		{"no quarantine", func(r *controlRun) {
			r.files["blockquarantines.json"] = quarantineList(nil)
		}, []string{"for ForcedStop"}},
		{"no quarantine list", noQuarantineList, []string{"setup: blockquarantines.json has no items"}},
		{"quarantined for another reason", func(r *controlRun) {
			r.files["blockquarantines.json"].(v1alpha1.BlockQuarantineList).Items[0].Spec.Reason = "UnplannedEnd"
		}, []string{"for ForcedStop"}},
		{"reused", func(r *controlRun) {
			r.record = append(r.record[:2], at(moved("b0", "Draining", "Cleaning"), 2*time.Second))
		}, []string{"want both in that order"}},
		{"quarantined before the drain", func(r *controlRun) {
			r.record = append(r.record[:1], at(moved("b0", "Serving", "Quarantined"), -time.Second), at(moved("b0", "Serving", "Draining"), 0))
		}, []string{"want both in that order"}},
		{"ended for another reason", func(r *controlRun) {
			re := r.files["force-stop/relayepoch.json"].(v1alpha1.RelayEpoch)
			re.Status.Node.EndReason = "PlannedEnd"
			r.files["force-stop/relayepoch.json"] = re
		}, []string{"want Ended for ForcedStop"}},
		{"a log cut before the stop", func(r *controlRun) { r.change("force-stop/call", func(c *placedCall) { c.callee = "" }) },
			[]string{"setup: ua-b does not hear ua-a until 12:00:12: pjsua.log ends at 12:00:01"}},
		{"logs that end before the stop", func(r *controlRun) {
			r.change("force-stop/call", func(c *placedCall) { c.caller, c.callee = "", "" })
		}, []string{"setup: ua-a does not hear ua-b until 12:00:12: pjsua.log ends", "ua-b does not hear ua-a until 12:00:12: pjsua.log ends"}},
		{"recordings that end before the stop", func(r *controlRun) { r.change("force-stop/call", func(c *placedCall) { c.seconds = 3 }) },
			[]string{"setup: ua-a does not hear ua-b until 12:00:12: the recording ends at 12:00:03", "ua-b does not hear"}},
		{"no recording", func(r *controlRun) { r.files["force-stop/call/ua-b/out/rec.wav"] = []byte{} }, []string{"setup: ua-b does not hear ua-a"}},
		{"silence before the stop", func(r *controlRun) { r.change("force-stop/call", func(c *placedCall) { c.gap = 9 }) },
			[]string{"setup: ua-b does not hear ua-a until 12:00:12: more than 15 frames of 20 ms under a quarter of the tone from 12:00:09.020"}},
		{"silence in the last second before the stop", func(r *controlRun) { r.change("force-stop/call", func(c *placedCall) { c.gap = 11 }) },
			[]string{"setup: ua-b does not hear ua-a until 12:00:12: more than 15 frames of 20 ms under a quarter of the tone from 12:00:11.020"}},
		{"a call placed during the drain", func(r *controlRun) { r.record[1] = at(moved("b0", "Serving", "Draining"), -6*time.Second) },
			[]string{"setup: ua-a does not hear ua-b until 12:00:12: the recording starts at 12:00:00, not 5s before the drain at 12:00:04"}},
		{"silence after the stop", func(r *controlRun) { r.change("force-stop/call", func(c *placedCall) { c.gap = 14 }) }, nil},
		{"call over before", func(r *controlRun) {
			r.change("force-stop/call", func(c *placedCall) { c.callee = request("RX", "BYE", "c1", "12:00:11") })
		}, []string{"setup: ua-b's call ended at 12:00:11"}},
	})
}

func TestForceStopNoExecutor(t *testing.T) {
	const name = "force-stop-no-executor"
	// Another claim's set comes first, with its last revision applied.
	sets := func(candidate, drained bool, applied int64) v1alpha1.SetAuthorityList {
		set := func(claim string, candidate, drained bool, applied int64) v1alpha1.SetAuthority {
			return v1alpha1.SetAuthority{Spec: v1alpha1.SetAuthoritySpec{ClaimUID: claim, Revision: 4, Candidate: candidate, Drained: drained},
				Status: v1alpha1.SetAuthorityStatus{Revision: applied}}
		}
		return v1alpha1.SetAuthorityList{Items: []v1alpha1.SetAuthority{set("u2", true, false, 4), set("u1", candidate, drained, applied)}}
	}
	// The drain of relay p1, forced wait after the executor had not applied
	// its set, comes after another relay's, which waited for nothing.
	drains := func(status metav1.ConditionStatus, reason string, wait time.Duration) v1alpha1.RelayDrainList {
		drain := func(pod string, status metav1.ConditionStatus, reason string, wait time.Duration) v1alpha1.RelayDrain {
			return v1alpha1.RelayDrain{Spec: v1alpha1.RelayDrainSpec{Target: v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{UID: pod}}},
				Status: v1alpha1.RelayDrainStatus{Conditions: []metav1.Condition{
					{Type: "CandidateRemoved", Status: status, Reason: reason, LastTransitionTime: metav1.NewTime(drainAt)},
					{Type: "Draining", Status: metav1.ConditionTrue, LastTransitionTime: metav1.NewTime(drainAt.Add(wait))}}}}
		}
		return v1alpha1.RelayDrainList{Items: []v1alpha1.RelayDrain{drain("p2", metav1.ConditionTrue, "Applied", 0), drain("p1", status, reason, wait)}}
	}
	// conditions keeps those conditions of relay p1's drain that keep names.
	conditions := func(keep string) v1alpha1.RelayDrainList {
		ds := drains(metav1.ConditionFalse, "NotApplied", 9*time.Second)
		s := &ds.Items[1].Status
		s.Conditions = slices.DeleteFunc(s.Conditions, func(c metav1.Condition) bool { return c.Type != keep })
		return ds
	}
	file := func(path string, v any) func(*controlRun) {
		return func(r *controlRun) { r.files[path] = v }
	}
	waiting := func(claim, epoch, phase string) func(*controlRun) {
		return file(name+"/relayepoch-waiting.json", epochOf("re-1", claim, epoch, phase))
	}
	passing := func() controlRun {
		r := forcedRun(name)
		waiting("u1", "e1", "Registrable")(&r)
		r.files[name+"/executor-stopped.txt"] = fmt.Append(nil, drainAt.UnixNano())
		r.files["relaydrains.json"] = drains(metav1.ConditionFalse, "NotApplied", 5*time.Second)
		r.files[name+"/sets-stopped.json"] = sets(false, true, 3)
		return r
	}
	judgeRuns(t, ForceStopNoExecutor, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"quarantined from Serving", func(r *controlRun) {
			r.record = append(r.record[:1], at(moved("b0", "Serving", "Quarantined"), 2500*time.Millisecond))
		}, nil},
		{"never quarantined", func(r *controlRun) { r.record = r.record[:2] }, []string{"never went to Quarantined"}},
		{"ended before the quarantine", file(name+"/pod.json", stoppedAt(drainAt.Add(time.Second))),
			[]string{"ended at 12:00:11, before its block was quarantined at 12:00:12"}},
		{"asked to drain without force", func(r *controlRun) {
			re := epochOf("re-1", "u1", "e1", "Registrable")
			re.Spec.Drain.Requested = true
			r.files[name+"/relayepoch-waiting.json"] = re
		}, []string{`epoch e1 was "Registrable" before the force, its drain requested true`}},
		{"drained without force", waiting("u1", "e1", "Draining"), []string{`epoch e1 was "Draining" before the force`}},
		{"ended before the force", waiting("u1", "e1", "Ended"), []string{`epoch e1 was "Ended" before the force`}},
		{"no epoch before the force", func(r *controlRun) { delete(r.files, name+"/relayepoch-waiting.json") }, []string{"setup: ", "relayepoch-waiting.json: no such file"}},
		{"an empty epoch", file(name+"/relayepoch-waiting.json", []byte("{}")), []string{`setup: relayepoch-waiting.json is of epoch "" of claim ""`}},
		{"another relay's epoch", waiting("u2", "e1", "Registrable"), []string{`setup: relayepoch-waiting.json is of epoch "e1" of claim "u2"`}},
		{"another epoch of the claim", waiting("u1", "e2", "Registrable"), []string{`setup: relayepoch-waiting.json is of epoch "e2" of claim "u1"`}},
		{"no drain", file("relaydrains.json", v1alpha1.RelayDrainList{}), []string{`setup: no RelayDrain of Pod UID "p1"`}},
		{"the drain waited 4 s", file("relaydrains.json", drains(metav1.ConditionFalse, "NotApplied", 4*time.Second)), []string{"setup: ", "want Draining at least 5s later"}},
		{"the drain did not wait", file("relaydrains.json", drains(metav1.ConditionFalse, "NotApplied", 0)), []string{"setup: ", "want Draining at least 5s later"}},
		{"the drain waited for something else", file("relaydrains.json", drains(metav1.ConditionFalse, "Mismatch", 9*time.Second)), []string{"setup: ", "want False for NotApplied"}},
		{"CandidateRemoved is True", file("relaydrains.json", drains(metav1.ConditionTrue, "NotApplied", 9*time.Second)), []string{"setup: ", "want False for NotApplied"}},
		{"no CandidateRemoved", file("relaydrains.json", conditions("Draining")), []string{"setup: ", "want False for NotApplied"}},
		{"no Draining", file("relaydrains.json", conditions("CandidateRemoved")), []string{"setup: ", "want Draining at least 5s later"}},
		{"the set was applied", file(name+"/sets-stopped.json", sets(false, true, 4)), []string{"setup: ", "has revision 4 of 4 applied"}},
		{"the set is a candidate", file(name+"/sets-stopped.json", sets(true, true, 3)), []string{"setup: ", "candidate true"}},
		{"the set is not marked drained", file(name+"/sets-stopped.json", sets(false, false, 3)), []string{"setup: ", "drained false"}},
		{"no set", file(name+"/sets-stopped.json", v1alpha1.SetAuthorityList{}), []string{"setup: no set of claim u1"}},
		{"no time, and ended before the quarantine", func(r *controlRun) {
			delete(r.files, name+"/executor-stopped.txt")
			r.files[name+"/pod.json"] = stoppedAt(drainAt.Add(time.Second))
		}, []string{"executor-stopped.txt: no such file", "ended at 12:00:11, before its block was quarantined at 12:00:12"}},
		{"silence after the executor stopped", func(r *controlRun) { r.change(name+"/call", func(c *placedCall) { c.gap = 11 }) },
			[]string{"setup: ua-b does not hear ua-a"}},
	})
}

func TestKamailioRestart(t *testing.T) {
	term := func(incarnation string) v1alpha1.ControlTerm {
		return v1alpha1.ControlTerm{Status: v1alpha1.ControlTermStatus{Incarnation: incarnation}}
	}
	opened := func(incarnation string, at time.Time) corev1.EventList {
		return corev1.EventList{Items: []corev1.Event{
			{Reason: "Opened", Message: "Kamailio admits new calls: 2 of 2 sets are applied in incarnation i1", FirstTimestamp: metav1.NewTime(drainAt.Add(-time.Hour))},
			{Reason: "Opened", Message: "Kamailio admits new calls: 2 of 2 sets are applied in incarnation " + incarnation, FirstTimestamp: metav1.NewTime(at)}}}
	}
	const denied, busy = `"Status":503,"Reason":"Not Ready"}` + "\n", `"Status":486,"Reason":"Busy Here"}` + "\n"
	const dropped = `{"Sent":"2026-12-17T12:00:20Z","Status":0}` + "\n"
	const noRelay = `"Status":503,"Reason":"No Relay"}` + "\n"
	answer := func(at, rest string) string {
		return `{"Sent":"2026-12-17T12:00:00Z","At":"2026-12-17T` + at + `Z",` + rest
	}
	// probe numbers its lines from 5.
	probe := func(lines ...string) func(*controlRun) {
		return func(r *controlRun) {
			var b []byte
			for i, l := range lines {
				b = append(b, strings.Replace(l, `{`, fmt.Sprintf(`{"N":%d,`, 5+i), 1)...)
			}
			r.files["kamailio-restart/probe.jsonl"] = b
		}
	}
	passing := func() controlRun {
		r := controlled("kamailio-restart", RestartCall, 60)
		r.journals["kamailio-restart"] = offers("c1", "c3")
		r.calls["kamailio-restart/call-after"] = placedCall{Call: NewCall, id: "c3", ip: "10.89.0.3", port: 1104, seconds: 10, gap: -1, invite: "12:00:30"}
		maps.Copy(r.files, map[string]any{
			"kamailio-restart/restart.txt": fmt.Append(nil, drainAt.UnixNano()), "kamailio-restart/events.json": opened("i2", drainAt.Add(15*time.Second)),
			"kamailio-restart/controlterm-before.json": term("i1"), "kamailio-restart/controlterm-after.json": term("i2"),
		})
		probe(answer("12:00:14", denied), answer("12:00:25.1", busy))(&r)
		return r
	}
	judgeRuns(t, KamailioRestart, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"let through before it opened", probe(answer("12:00:14", denied), answer("12:00:20", busy)), []string{"an INVITE got through at 12:00:20.000, before the executor opened Kamailio at 12:00:25"}},
		{"let through before and after it opened", probe(answer("12:00:14", denied), answer("12:00:20", busy), answer("12:00:25.1", busy)),
			[]string{"an INVITE got through at 12:00:20.000, before the executor opened Kamailio at 12:00:25"}},
		{"open from the start", probe(answer("12:00:25", busy)), []string{"the first answer, at 12:00:25, was 486 Busy Here, want 503 Not Ready"}},
		{"open without a set", probe(answer("12:00:14", noRelay), answer("12:00:25.1", busy)), []string{"was 503 No Relay, want 503 Not Ready"}},
		{"open without a set after a while", probe(answer("12:00:14", denied), answer("12:00:25.1", noRelay), answer("12:00:25.2", busy)), []string{"got 503 No Relay"}},
		{"never open", probe(answer("12:00:14", denied)), []string{"no INVITE got through"}},
		{"another failure", probe(answer("12:00:14", denied), answer("12:00:25", `"Status":500,"Reason":"x"}`)), []string{"got 500 x at 12:00:25.000, want the callee's 486"}},
		{"another failure after one got through", probe(answer("12:00:14", denied), answer("12:00:25.1", busy), answer("12:00:25.2", `"Status":500,"Reason":"x"}`)),
			[]string{"got 500 x at 12:00:25.200, want the callee's 486"}},
		{"refused after one got through", probe(answer("12:00:14", denied), answer("12:00:25.1", busy), answer("12:00:25.2", denied)), nil},
		{"no answers", probe(), []string{"setup: probe.jsonl has 0 of"}},
		{"an INVITE dropped", probe(answer("12:00:14", denied), answer("12:00:25.1", busy), dropped), []string{"the INVITE sent at 12:00:20.000 got no answer"}},
		{"a line lost", probe(answer("12:00:14", denied), "", answer("12:00:25.1", busy)), []string{"setup: probe.jsonl has 2 of the INVITEs 5 to 7"}},
		{"an earlier INVITE answered later", func(r *controlRun) {
			probe(answer("12:00:14", denied), answer("12:00:25.1", busy))(r)
			b := r.files["kamailio-restart/probe.jsonl"].([]byte)
			r.files["kamailio-restart/probe.jsonl"] = append(b, `{"N":2,"At":"2026-12-17T12:00:14Z",`+denied...)
		}, nil},
		{"cut answers", probe(answer("12:00:14", denied), `{"Sent`), []string{"setup: probe.jsonl"}},
		{"not restarted", func(r *controlRun) { r.files["kamailio-restart/controlterm-after.json"] = term("i1") }, []string{`setup: Kamailio's incarnation is "i1"`}},
		{"no incarnation after", func(r *controlRun) { r.files["kamailio-restart/controlterm-after.json"] = term("") }, []string{`setup: Kamailio's incarnation is ""`}},
		{"let through just before the Event", probe(answer("12:00:14", denied), answer("12:00:24.5", busy)), nil},
		{"let through too long before the Event", probe(answer("12:00:14", denied), answer("12:00:24.4", busy)), []string{"before the executor opened Kamailio"}},
		{"no Event", func(r *controlRun) { r.files["kamailio-restart/events.json"] = opened("i9", drainAt) }, []string{"no Event says"}},
		{"media lost in the restart", func(r *controlRun) { r.change("kamailio-restart/call", func(c *placedCall) { c.gap = 11 }) }, []string{"ua-b does not hear ua-a throughout"}},
		{"no call after", func(r *controlRun) { r.journals["kamailio-restart"] = offers("c1") }, []string{"no request of call c3"}},
	})
}

// kamailio_restart stops Kamailio only once the blocks of the relays
// drained before are Available again.
func TestKamailioRestartAfterBlocks(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	script := `source "$1/test/e2e/g2/control.sh" "$2"
for c in drain-sigterm end-calls; do
  mkdir "$out/$c"
  echo "{\"spec\": {\"node\": \"w1\", \"block\": \"block-of-$c\"}}" >"$out/$c/relayepoch.json"
done
call_up() { mkdir "$out/$1"; }
for f in sleep term make_probe; do eval "$f() { :; }"; done
# Each block is Available at the second look.
freed() { [[ -e $out/$2 ]] || { touch "$out/$2"; return 1; }; echo "$2 Available" >>"$out/calls"; }
fake_exec() { echo "$1 $2" >>"$out/calls"; exit; }
runtime=fake_exec name=c
kamailio_restart`
	if b, err := exec.Command("bash", "-c", script, "restart", repo, out).CombinedOutput(); err != nil {
		t.Fatalf("kamailio_restart: %v\n%s", err, b)
	}
	b, err := os.ReadFile(filepath.Join(out, "calls"))
	if want := "block-of-drain-sigterm Available\nblock-of-end-calls Available\nexec c-control-plane\n"; err != nil || string(b) != want {
		t.Errorf("kamailio_restart's calls = %q, %v; want %q", b, err, want)
	}
}
