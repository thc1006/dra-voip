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
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Twice is what K04's two-containers control saw. With the binding of
// relay-pods.dra.voip deleted (Unbound), voip-controller's identity made
// Pod, whose two relay containers use one template claim, Claim. Gate
// is the claim's gateIngress, Epochs and Quarantines what the API held
// at the end, and Record the record of dra-voip-node on the Pod's node,
// whose last event before the Pod was made is Mark. Pod is as it was after
// At, zero when no time was read.
type Twice struct {
	Unbound     bool
	Pod         corev1.Pod
	At          time.Time
	Claim       resourceapi.ResourceClaim
	Gate        files.EndpointListener
	Epochs      []v1alpha1.RelayEpoch
	Quarantines []v1alpha1.BlockQuarantine
	Record      []events.Event
	Mark        events.Event
}

// twiceInput returns what the files of a two-containers run hold.
func twiceInput(f *runFiles) Twice {
	end := f.snapshot("2-twice")
	relay := end.relay("voip-ns1", "twice")
	return Twice{
		Unbound:     f.unbound("relay-pods.dra.voip"),
		Pod:         relay.Pod,
		At:          f.at("twice-at.txt"),
		Claim:       relay.Claim,
		Gate:        f.gate("twice"),
		Epochs:      end.epochs,
		Quarantines: end.quarantines,
		Record:      f.record("dra-voip-node-" + f.node(relay.Pod)),
		Mark:        f.last("dra-voip-node-before-twice"),
	}
}

// startBudget is how long voip-relay asks for its epoch before it ends
// (internal/relay), and 10 s more to start and to end.
const startBudget = 130 * time.Second

// overdue reports whether two containers of p still ran at at, each for
// longer than startBudget.
func overdue(p corev1.Pod, at time.Time) bool {
	n := 0
	for _, s := range p.Status.ContainerStatuses {
		if r := s.State.Running; r != nil && at.Sub(r.StartedAt.Time) > startBudget {
			n++
		}
	}
	return n > 1
}

// TwoContainers judges k04-two-containers: the claim has one epoch, in
// the record and as a RelayEpoch; the second process was stopped, by
// AuthorizeStart's AlreadyAuthorized or by its container's end while
// the other, Ready, holds the epoch; whatever the record shows, both did
// not run on past startBudget; no socket set lists two sockets on
// gateIngress; and a socket held from a second PID namespace moves the
// block to Quarantined with a BlockQuarantine for ForeignSocket. A
// binding still there or a second container that never started voids
// it, as does a record with a gap or no sign of how the second process
// was stopped. Otherwise a content reason says how.
func TwoContainers(w Twice) Observation {
	c := check{kind: "k04-two-containers"}
	uid := string(w.Claim.UID)
	_, block, _ := strings.Cut(device(w.Claim), "/")
	if !w.Unbound {
		c.voidf("precondition", "the binding of relay-pods.dra.voip was still there")
	}
	started := 0
	for _, s := range w.Pod.Status.ContainerStatuses {
		if s.ContainerID != "" {
			started++
		}
	}
	if started < 2 {
		c.voidf("precondition", "%d containers of %s started, not 2", started, w.Pod.Name)
	}
	if n := len(slices.DeleteFunc(slices.Clone(w.Epochs), func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID != uid })); n != 1 {
		c.fail("claim %s has %d RelayEpochs, not 1", uid, n)
	}
	after, ok := Since(w.Record, w.Mark)
	if !ok {
		c.voidf("observation-requirement", "dra-voip-node's record has a gap or is not the one of event %d", w.Mark.Seq)
	}
	proto, local := socketOf(w.Gate)
	epochs, refused, quarantined := map[string]bool{}, false, false
	namespaces := map[uint64]bool{}
	for _, e := range after {
		var d struct {
			Claim, Result, Epoch, Block, To string
			Sockets                         []struct {
				Proto  sockdiag.Proto
				Local  string
				PIDNSs []uint64
			}
		}
		if json.Unmarshal(e.Data, &d) != nil {
			continue
		}
		switch {
		case e.Kind == "authorize-result" && d.Claim == uid && d.Result == "OK":
			epochs[d.Epoch] = true
		case e.Kind == "authorize-result" && d.Claim == uid && d.Result == "AlreadyAuthorized":
			refused = true
		case e.Kind == "block-state" && d.Block == block && d.To == "Quarantined":
			quarantined = true
		case e.Kind == "socket-set" && d.Block == block:
			gates := 0
			for _, s := range d.Sockets {
				if s.Proto == proto && s.Local == local {
					gates++
				}
				for _, ns := range s.PIDNSs {
					namespaces[ns] = true
				}
			}
			if gates > 1 {
				c.fail("event %d lists %d sockets on gateIngress %s", e.Seq, gates, local)
			}
		}
	}
	if len(epochs) > 1 || ok && len(epochs) == 0 {
		c.fail("claim %s was authorized %d epochs", uid, len(epochs))
	}
	how := ""
	if refused {
		how = "AuthorizeStart of claim " + uid + " answered AlreadyAuthorized"
	}
	// Both containers share the socket that the readiness probe asks, so a
	// Ready one holds the epoch only once the other has ended.
	st := w.Pod.Status.ContainerStatuses
	if i := slices.IndexFunc(st, func(s corev1.ContainerStatus) bool { return s.State.Terminated != nil }); how == "" && i >= 0 &&
		slices.ContainsFunc(st, func(s corev1.ContainerStatus) bool { return s.Ready }) {
		how = fmt.Sprintf("container %s ended with exit code %d and no epoch: %+q", st[i].Name, st[i].State.Terminated.ExitCode, st[i].State.Terminated.Message)
	}
	switch {
	case overdue(w.Pod, w.At):
		c.fail("two containers of %s still ran at %s, each over %s after its start", w.Pod.Name, w.At.UTC().Format(time.RFC3339), startBudget)
	case how == "" && ok:
		c.voidf("observation-requirement", "no AuthorizeStart of claim %s was refused and no container of %s ended while the other was Ready", uid, w.Pod.Name)
	}
	bq := slices.ContainsFunc(w.Quarantines, func(q v1alpha1.BlockQuarantine) bool {
		return q.Spec.Block == block && q.Spec.Reason == "ForeignSocket"
	})
	if len(namespaces) > 1 && (ok && !quarantined || !bq) {
		c.fail("sockets of %s were held from %d PID namespaces, but it was Quarantined %v and has a ForeignSocket BlockQuarantine %v", block, len(namespaces), quarantined, bq)
	}
	o := c.done()
	if o.Result != "void" && how != "" {
		o.Reasons = append(o.Reasons, runjson.Reason("content/"+c.kind+": "+how))
	}
	return o
}
