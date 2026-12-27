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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

func TestRejectsAs(t *testing.T) {
	const byName = `Error from server (Forbidden): error when creating "second.json": pods "second" is forbidden: ` +
		`ValidatingAdmissionPolicy 'relay-pods.dra.voip' with binding 'relay-pods.dra.voip' denied request: ` +
		"a relay Pod gets its claim from a template, not by resourceClaimName\n"
	request := func(name, policy, message, reply string) Request {
		return Request{Name: name, Policy: policy, Message: message, Reply: reply}
	}
	second := request("resource-claim-name", "relay-pods.dra.voip", "a relay Pod gets its claim from a template", byName)
	control := Request{Name: "controller-pod", Control: true, Allowed: true, Reply: `{"kind": "Pod"}`}
	for _, tc := range []struct {
		name     string
		requests []Request
		want     runjson.JudgmentResult
	}{
		{"denied as it should be", []Request{second, control, request("admin-pod", "", "", byName)}, "holds"},
		{"nothing sent", nil, "void"},
		{"allowed", []Request{{Name: "admin-pod", Allowed: true, Reply: `{"kind": "Pod"}`}}, "fail"},
		{"denied by another policy", []Request{request("resource-claim-name", "relay-images.dra.voip", "", byName)}, "void"},
		{"denied with another message", []Request{request("second-container", "relay-pods.dra.voip", "exactly one container", byName)}, "void"},
		{"refused, not by a policy", []Request{request("admin-pod", "", "", `Error from server (NotFound): namespaces "voip-ns9" not found`)}, "void"},
		{"control denied", []Request{second, {Name: "controller-pod", Control: true, Reply: byName}}, "void"},
	} {
		o := RejectsAs("k05-admission-rejects", tc.requests)
		if o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
		for _, r := range o.Reasons {
			if o.Kind != "k05-admission-rejects" || !strings.Contains(string(r), "/k05-admission-rejects: ") {
				t.Errorf("%s: got kind %s and reason %q, want k05-admission-rejects in both", tc.name, o.Kind, r)
			}
		}
	}
}

func TestSince(t *testing.T) {
	r := record("register", `{}`, "prepare", `{}`, "prepare-result", `{}`)
	earlier := processBefore()
	stop := events.Event{Seq: 4, Kind: "stop"}
	other := events.Event{Seq: 4, Process: "p2", Kind: "prepare"}
	timed := record("register", `{}`, "prepare", `{}`, "prepare-result", `{}`)
	for i := range timed {
		timed[i].Realtime = int64(i + 1)
	}
	// The clock was set back after its first event.
	back := []events.Event{{Seq: 1, Process: "p1", Realtime: 300}, {Seq: 2, Process: "p1", Realtime: 100}, {Seq: 3, Process: "p1", Realtime: 110}}
	for _, tc := range []struct {
		name   string
		record []events.Event
		mark   events.Event
		want   int
		ok     bool
	}{
		{"after the mark", r, r[0], 2, true},
		{"mark is the last event", r, r[2], 0, true},
		{"a restart before the mark", slices.Concat(earlier, r), r[0], 2, true},
		{"a restart after the mark", slices.Concat(r, []events.Event{stop}, earlier), r[0], 5, true},
		{"killed after the mark", slices.Concat(r, earlier), r[0], 4, false},
		{"killed at the mark", slices.Concat(r, earlier), r[2], 2, false},
		{"stopped, then killed", slices.Concat(r, []events.Event{stop}, earlier, r), r[0], 8, false},
		{"start of the next process lost", append(slices.Clip(r), other), r[0], 3, false},
		{"gap", []events.Event{r[0], r[2]}, r[0], 1, false},
		{"gap, times", []events.Event{timed[0], timed[2]}, timed[0], 1, false},
		{"first event lost, times", timed[1:], timed[0], 2, false},
		{"mark absent, times", timed[:2], timed[2], 0, false},
		{"mark absent, clock set back", []events.Event{back[0], back[2]}, back[1], 1, false},
		{"mark absent, another process", append(slices.Clip(back[:1]), events.Event{Seq: 1, Process: "p2", Realtime: 120}), back[1], 1, false},
		{"mark absent", r[:2], r[2], 0, false},
		{"mark of another process", r, events.Event{Seq: 1, Realtime: 7}, 0, false},
		{"no mark", timed, events.Event{}, 0, false},
	} {
		after, ok := Since(tc.record, tc.mark)
		if len(after) != tc.want || ok != tc.ok {
			t.Errorf("%s: got %d events, %v, want %d, %v", tc.name, len(after), ok, tc.want, tc.ok)
		}
	}
}

// journalLine is a line of kubelet's journal at t; with a claim, the
// call of NodePrepareResources for it.
func journalLine(t time.Time, claim string) string {
	msg := "prober.go:120] \"Probe succeeded\""
	if claim != "" {
		msg = `dra_plugin.go:97] "Calling NodePrepareResources rpc" driverName="dra.voip" request="claims:{namespace:\"voip-ns1\"  uid:\"` + claim + `\"  name:\"relay-1-endpoint-x8llv\"}"`
	}
	return fmt.Sprintf("%s worker kubelet[268]: I1210 %s %s\n", t.Format("2006-01-02T15:04:05.000000-07:00"), t.Format("15:04:05.000000"), msg)
}

// shared returns a watch-negative control that holds: relay-1's claim c1
// was prepared before the second Pod, at t0, and never after.
func shared() Shared {
	t0 := time.Date(2026, 12, 10, 2, 10, 0, 0, time.UTC)
	claim := func(pods ...types.UID) resourceapi.ResourceClaim {
		cl := running("relay-1", "worker", "a0").Claim
		cl.UID = "c1"
		cl.Status.ReservedFor = nil
		for _, p := range pods {
			cl.Status.ReservedFor = append(cl.Status.ReservedFor, resourceapi.ResourceClaimConsumerReference{Resource: "pods", UID: p})
		}
		return cl
	}
	second := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "second", UID: "second-uid", CreationTimestamp: metav1.NewTime(t0)}}
	second.Spec.NodeName = "worker"
	r := record("register", `{}`, "prepare", `{"claims":["c1"]}`, "prepare-result", `{"claim":"c1","cdiID":"dra.voip/endpoint=claim-c1"}`,
		"authorize-result", `{"claim":"c1","result":"AlreadyAuthorized"}`)
	return Shared{Unbound: true, Node: "worker", Second: second, Before: claim("relay-1-uid"), Whole: true,
		Claims:  []resourceapi.ResourceClaim{claim("relay-1-uid"), claim("relay-1-uid", "second-uid"), claim("relay-1-uid")},
		Journal: journalLine(t0.Add(-time.Minute), "") + journalLine(t0.Add(-50*time.Second), "c1") + journalLine(t0.Add(time.Minute), ""),
		Record:  r, Mark: r[2], End: t0.Add(50 * time.Second),
		Gate: files.EndpointListener{BindIP: "10.89.3.2", Port: 25001, Transport: "UDP"}}
}

// quarantined returns a watch-negative control in which dra-voip-node
// quarantines a0 as k04-quarantine wants.
func quarantined() Shared {
	s := shared()
	s.Record = append(s.Record, record("a", "", "b", "", "c", "", "d", "",
		"socket-set", `{"block":"a0","sockets":[{"proto":1,"local":"10.89.3.2:25001","inode":7,"pidNSs":[9]}]}`,
		"block-state", `{"block":"a0","from":"Starting","to":"Quarantined"}`)[4:]...)
	sl := slice("worker", "worker", "a0")
	sl.Spec.Devices[0].Taints = []resourceapi.DeviceTaint{{Key: "dra.voip/state", Value: "Quarantined", Effect: resourceapi.DeviceTaintEffectNoSchedule}}
	s.Slices = []resourceapi.ResourceSlice{sl}
	s.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Node: "worker", Block: "a0", Reason: "SecondConsumer",
		ObservedAt: s.Second.CreationTimestamp.Add(5 * time.Second).Format(time.RFC3339Nano)}}}
	s.Events = []corev1.Event{{Reason: "BlockQuarantined", Message: "a0 has a second consumer"}}
	return s
}

func TestQuarantine(t *testing.T) {
	twoSockets := json.RawMessage(`{"block":"a0","sockets":[{"proto":1,"local":"10.89.3.2:25001","inode":7},{"proto":1,"local":"10.89.3.2:25001","inode":8}]}`)
	for _, tc := range []struct {
		name   string
		change func(*Shared)
		want   runjson.JudgmentResult
	}{
		{"quarantined", func(*Shared) {}, "holds"},
		{"nothing happens", func(s *Shared) { *s = shared() }, "fail"},
		{"binding still there", func(s *Shared) { s.Unbound = false }, "void"},
		{"on another node, nothing happens", func(s *Shared) {
			*s = shared()
			s.Second.Spec.NodeName = "worker2"
		}, "void"},
		{"claim watch broke", func(s *Shared) { s.Whole = false }, "void"},
		{"claim watch broke, no BlockQuarantine", func(s *Shared) { s.Whole, s.Quarantines = false, nil }, "fail"},
		{"claim watch broke before the second Pod, nothing happens", func(s *Shared) {
			*s = shared()
			s.Whole, s.Claims = false, s.Claims[:1]
		}, "void"},
		{"claim not reserved for the second Pod by the end, nothing happens", func(s *Shared) {
			*s = shared()
			s.Claims, s.After = s.Claims[:1], s.Claims[1]
		}, "void"},
		{"the second Pod started, nothing happens", func(s *Shared) {
			*s = shared()
			s.Second.Status.ContainerStatuses = []corev1.ContainerStatus{{ContainerID: "containerd://c"}}
		}, "fail"},
		{"claim watch broke before the second Pod, which did not start, nothing happens", func(s *Shared) {
			*s = shared()
			s.Whole, s.Claims = false, s.Claims[:1]
			s.Second.Status.ContainerStatuses = []corev1.ContainerStatus{{}}
		}, "void"},
		{"claim watch broke before the second Pod, which started, nothing happens", func(s *Shared) {
			*s = shared()
			s.Whole, s.Claims = false, s.Claims[:1]
			s.Second.Status.ContainerStatuses = []corev1.ContainerStatus{{ContainerID: "containerd://c"}}
		}, "fail"},
		{"claim watch broke before the second Pod, quarantined without a BlockQuarantine", func(s *Shared) {
			s.Whole, s.Claims, s.Quarantines = false, s.Claims[:1], nil
		}, "fail"},
		{"claim watch broke before the second Pod, which has the claim after, nothing happens", func(s *Shared) {
			*s = shared()
			s.Whole, s.Claims, s.After = false, s.Claims[:1], s.Claims[1]
		}, "fail"},
		{"claim watch broke before the second Pod, second bind", func(s *Shared) {
			s.Whole, s.Claims = false, s.Claims[:1]
			s.Record = append(s.Record, events.Event{Seq: 7, Kind: "socket-set", Data: twoSockets})
		}, "fail"},
		{"record with a gap", func(s *Shared) { s.Record = s.Record[1:] }, "void"},
		{"not in the record", func(s *Shared) { s.Record = s.Record[:5] }, "fail"},
		{"slice without the taint", func(s *Shared) { s.Slices[0].Spec.Devices[0].Taints = nil }, "fail"},
		{"taint within the bound", func(s *Shared) { s.End = s.Second.CreationTimestamp.Add(8 * time.Second) }, "holds"},
		{"still Starting within the bound", func(s *Shared) {
			s.Slices[0].Spec.Devices[0].Taints[0].Value = "Starting"
			s.End = s.Second.CreationTimestamp.Add(8 * time.Second)
		}, "void"},
		{"still Starting after the bound", func(s *Shared) { s.Slices[0].Spec.Devices[0].Taints[0].Value = "Starting" }, "fail"},
		{"no slice of the node", func(s *Shared) { s.Slices[0].Spec.NodeName = new("worker2") }, "void"},
		{"Quarantined only in another driver's slice", func(s *Shared) {
			other := *s.Slices[0].DeepCopy()
			other.Spec.Driver = "gpu.example.com"
			s.Slices[0].Spec.Devices[0].Taints[0].Value = "Starting"
			s.Slices = append(s.Slices, other)
		}, "fail"},
		{"taint with another effect", func(s *Shared) {
			s.Slices[0].Spec.Devices[0].Taints[0].Effect = resourceapi.DeviceTaintEffectNoExecute
		}, "fail"},
		{"no BlockQuarantine", func(s *Shared) { s.Quarantines[0].Spec.Block = "a1" }, "fail"},
		{"no Event", func(s *Shared) { s.Events = nil }, "fail"},
		{"second bind", func(s *Shared) {
			s.Record = append(s.Record, events.Event{Seq: 7, Kind: "socket-set", Data: twoSockets})
		}, "fail"},
	} {
		s := quarantined()
		tc.change(&s)
		if o := Quarantine(s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

func TestDeviceState(t *testing.T) {
	state := resourceapi.DeviceTaint{Key: "dra.voip/state", Value: "Starting", Effect: resourceapi.DeviceTaintEffectNoSchedule}
	other := resourceapi.DeviceTaint{Key: "example.com/x", Value: "Prepared", Effect: resourceapi.DeviceTaintEffectNoSchedule}
	noExecute := state
	noExecute.Effect = resourceapi.DeviceTaintEffectNoExecute
	for _, tc := range []struct {
		name   string
		taints []resourceapi.DeviceTaint
		want   string
	}{
		{"no taint", nil, ""},
		{"an unrelated key", []resourceapi.DeviceTaint{other}, ""},
		{"after an unrelated key", []resourceapi.DeviceTaint{other, state}, "Starting"},
		{"another effect", []resourceapi.DeviceTaint{noExecute}, ""},
	} {
		if got := DeviceState(resourceapi.Device{Taints: tc.taints}); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestNoSecondPrepare(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 2, 10, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*Shared)
		want   runjson.JudgmentResult
	}{
		{"prepared once, before the second Pod", func(*Shared) {}, "holds"},
		{"binding still there", func(s *Shared) { s.Unbound = false }, "void"},
		{"second Pod on another node", func(s *Shared) { s.Second.Spec.NodeName = "worker2" }, "void"},
		{"claim not reserved for the second Pod", func(s *Shared) { s.Claims = s.Claims[:1] }, "void"},
		{"claim not reserved for the second Pod by the end", func(s *Shared) {
			s.Claims, s.After = s.Claims[:1], s.Claims[1]
		}, "void"},
		{"claim watch broke", func(s *Shared) { s.Whole = false }, "void"},
		{"claim watch broke, another device before", func(s *Shared) {
			s.Whole, s.Claims[1].Status.Allocation.Devices.Results[0].Device = false, "a1"
		}, "fail"},
		{"claim watch broke, another device after", func(s *Shared) {
			s.Whole, s.After = false, *s.Claims[1].DeepCopy()
			s.After.Status.Allocation.Devices.Results[0].Device = "a1"
		}, "fail"},
		{"claim watch broke before the second Pod, dra-voip-node gets a Prepare", func(s *Shared) {
			s.Whole, s.Claims = false, s.Claims[:1]
			s.Record = append(s.Record, record("a", "", "b", "", "c", "", "d", "", "prepare", `{"claims":["c1"]}`)[4])
		}, "fail"},
		{"claim watch broke, second Pod on another node, prepared there", func(s *Shared) {
			s.Whole, s.Second.Spec.NodeName = false, "worker2"
			s.Journal += journalLine(t0.Add(70*time.Second), "c1")
		}, "void"},
		{"on another node, prepared there", func(s *Shared) {
			s.Second.Spec.NodeName = "worker2"
			s.Journal += journalLine(t0.Add(70*time.Second), "c1")
		}, "void"},
		{"another device after", func(s *Shared) { s.Claims[2].Status.Allocation.Devices.Results[0].Device = "a1" }, "fail"},
		{"another claim of relay-1 with another device", func(s *Shared) {
			cl := s.Claims[2].DeepCopy()
			cl.UID = "c2"
			cl.Status.Allocation.Devices.Results[0].Device = "a1"
			s.Claims = append(s.Claims, *cl)
		}, "holds"},
		{"kubelet prepares it again", func(s *Shared) { s.Journal += journalLine(t0.Add(70*time.Second), "c1") }, "fail"},
		{"journal ends early", func(s *Shared) { s.End = t0.Add(2 * time.Minute) }, "void"},
		{"journal starts late", func(s *Shared) {
			s.Journal = journalLine(t0.Add(time.Second), "") + journalLine(t0.Add(time.Minute), "")
		}, "void"},
		{"dra-voip-node gets a Prepare", func(s *Shared) {
			s.Record = append(s.Record, record("a", "", "b", "", "c", "", "d", "", "prepare", `{"claims":["c9","c1"]}`)[4])
		}, "fail"},
		{"record with a gap", func(s *Shared) {
			s.Record = append(s.Record, record("a", "", "b", "", "c", "", "d", "", "e", "", "f", "")[5])
		}, "void"},
		{"record of a new process", func(s *Shared) { s.Mark.Realtime = 1 }, "void"},
	} {
		s := shared()
		tc.change(&s)
		if o := NoSecondPrepare(s); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}

// TestNoSecondPrepareOnKind judges claim versions that a watch-negative
// run on kind saw: after relay-1 and the second Pod failed,
// kube-controller-manager deallocated and deleted the claim and made
// another one for relay-1, all before End.
func TestNoSecondPrepareOnKind(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "k04-watch-negative-claims.json"))
	var list resourceapi.ResourceClaimList
	if err == nil {
		err = json.Unmarshal(b, &list)
	}
	if err != nil {
		t.Fatal(err)
	}
	s := shared()
	s.Before, s.Claims = list.Items[0], list.Items
	s.Second.UID = "76ff689b-ab40-4988-9dd9-445f2c013fbe"
	if o := NoSecondPrepare(s); o.Result != "holds" {
		t.Errorf("got %s %q, want holds", o.Result, o.Reasons)
	}
}

// admin returns an adminaccess-prepare control as k04-adminaccess-prepare-reject
// wants it.
func admin() Admin {
	const refused = `{"claim":"c2","error":"claim c2: allocation with admin access or tolerations","retry":false}`
	cl := running("admin", "worker2", "b0").Claim
	cl.UID = "c2"
	cl.Status.Allocation.Devices.Results[0].AdminAccess = new(true)
	r := record("register", `{}`, "prepare", `{"claims":["c2"]}`, "prepare-result", refused)
	return Admin{Unbound: true, Labeled: true, Bound: true, Claim: cl, Record: r, Mark: r[0]}
}

func TestAdminPrepare(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Admin)
		want   runjson.JudgmentResult
	}{
		{"refused by item 2", func(*Admin) {}, "holds"},
		{"prepared", func(a *Admin) {
			a.Record = append(a.Record, record("a", "", "b", "", "c", "", "prepare-result", `{"claim":"c2","cdiID":"dra.voip/endpoint=claim-c2"}`)[3])
		}, "fail"},
		{"a block went to Prepared", func(a *Admin) {
			a.Record = append(a.Record, record("a", "", "b", "", "c", "", "block-state", `{"block":"b0","from":"Available","to":"Prepared"}`)[3])
		}, "fail"},
		{"binding still there", func(a *Admin) { a.Unbound = false }, "void"},
		{"no admin access label", func(a *Admin) { a.Labeled = false }, "void"},
		{"no RoleBinding", func(a *Admin) { a.Bound = false }, "void"},
		{"allocated without admin access", func(a *Admin) { a.Claim.Status.Allocation.Devices.Results[0].AdminAccess = nil }, "void"},
		{"allocated without admin access and prepared", func(a *Admin) {
			a.Claim.Status.Allocation.Devices.Results[0].AdminAccess = nil
			a.Record[2].Data = json.RawMessage(`{"claim":"c2","cdiID":"dra.voip/endpoint=claim-c2"}`)
		}, "void"},
		{"never prepared", func(a *Admin) { a.Record = a.Record[:2] }, "void"},
		{"refused for another reason", func(a *Admin) {
			a.Record[2].Data = json.RawMessage(`{"claim":"c2","error":"claim c2 is not reserved for one Pod"}`)
		}, "void"},
		{"record with a gap", func(a *Admin) { a.Record = append(a.Record[:1], a.Record[2]) }, "void"},
	} {
		a := admin()
		tc.change(&a)
		if o := AdminPrepare(a); o.Result != tc.want {
			t.Errorf("%s: got %s %q, want %s", tc.name, o.Result, o.Reasons, tc.want)
		}
	}
}
