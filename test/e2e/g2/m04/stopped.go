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
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// Stop is m04lab.sh's stopped.json: when and why it stopped early, and the
// relay, with its claim's UID once its Pod was Ready, or the block that did
// not come up, if that was why.
type Stop struct {
	At                       time.Time
	Why, Relay, Claim, Block string
	err                      error // why stopped.json could not be read
}

// podWait and candidateWait are under the 300 s that m04lab.sh gives a
// relay's Pod and the 600 s it then gives its set to be a candidate.
const (
	podWait       = 4 * time.Minute
	candidateWait = 9 * time.Minute
)

// readStop returns dir's stopped.json, or nil without one.
func readStop(dir string) *Stop {
	s := &Stop{}
	s.err = g2.ReadJSON(dir, "stopped.json", s)
	if errors.Is(s.err, fs.ErrNotExist) {
		return nil
	}
	return s
}

// at returns when the run stopped, or a zero time for one that did not.
func (s *Stop) at() time.Time {
	if s == nil {
		return time.Time{}
	}
	return s.At
}

// judge returns why the stop fails the run in dir: s.Relay got no Pod in a
// minute, had one aborted by voip-controller or not Ready podWait after its
// creation, or its set was no candidate candidateWait after its Pod became
// Ready, or s.Block did not become Available. Any other stop is void, as
// is one with a Node that was not Ready or is under pressure, an image not
// pulled or a file it cannot read.
func (s Stop) judge(dir string) error {
	fail, err := s.failure(dir)
	switch {
	case s.err != nil:
		return void(s.err)
	case err != nil:
		return fmt.Errorf("%s: %w", s.Why, void(err))
	case fail != "":
		return fmt.Errorf("%s: %s", s.Why, fail)
	}
	return fmt.Errorf("%s: %w", s.Why, ErrVoid)
}

func (s Stop) failure(dir string) (string, error) {
	var nodes corev1.NodeList
	var relays v1alpha1.RelayList
	err := g2.ReadJSON(dir, "nodes.json", &nodes)
	if s.Relay != "" {
		err = errors.Join(err, g2.ReadJSON(dir, "relays.json", &relays))
	}
	if err != nil {
		return "", err
	}
	if len(nodes.Items) == 0 {
		return "", errors.New("nodes.json has no Node")
	}
	i := slices.IndexFunc(relays.Items, func(r v1alpha1.Relay) bool { return r.Name == s.Relay })
	since := s.At.Add(-time.Minute)
	if i >= 0 {
		since = relays.Items[i].CreationTimestamp.Time
	}
	for _, n := range nodes.Items {
		if err := healthy(n, since); err != nil {
			return "", err
		}
	}
	if i >= 0 {
		return s.relayFailure(dir, relays.Items[i])
	}
	if s.Block != "" {
		return s.blockFailure(dir)
	}
	return "", nil
}

// blockFailure returns why s.Block did not become Available by the node's
// record and the ResourceSlices, read after the stop.
func (s Stop) blockFailure(dir string) (string, error) {
	r, err := Read(dir)
	var now resourceapi.ResourceSliceList
	if err := errors.Join(err, r.EventsErr, g2.ReadJSON(dir, "resourceslices.json", &now)); err != nil {
		return "", err
	}
	if av, ok := r.Available(s.Block); ok {
		return "", fmt.Errorf("it became Available at %s", clock(av))
	}
	if err := r.eventsLost(); err != nil {
		return "", err
	}
	ds := devices(now.Items)
	if _, ok := ds[s.Block]; ok {
		return "", errors.New("the ResourceSlices have it")
	}
	if _, ok := ds[r.Holder.Spec.Block]; !ok {
		return "", fmt.Errorf("the ResourceSlices lack block %s too", r.Holder.Spec.Block)
	}
	return "dra-voip-node has no Available event of it, and the ResourceSlices lack it", nil
}

// healthy returns an error unless n has been Ready from since on and is
// under no pressure.
func healthy(n corev1.Node, since time.Time) error {
	ready := false
	for _, c := range n.Status.Conditions {
		switch {
		case c.Type == corev1.NodeReady:
			ready = c.Status == corev1.ConditionTrue && !c.LastTransitionTime.After(since)
		case c.Status == corev1.ConditionTrue:
			return fmt.Errorf("node %s has %s", n.Name, c.Type)
		}
	}
	if !ready {
		return fmt.Errorf("node %s was not Ready all the time from %s", n.Name, clock(since))
	}
	return nil
}

// relayFailure returns how relay r failed to start, if it did.
func (s Stop) relayFailure(dir string, r v1alpha1.Relay) (string, error) {
	if n := len(r.Status.AbortedPodUIDs); n > 0 {
		return fmt.Sprintf("voip-controller aborted %d of its Pods", n), nil
	}
	var pods corev1.PodList
	if err := g2.ReadJSON(dir, "pods.json", &pods); err != nil {
		return "", err
	}
	i := slices.IndexFunc(pods.Items, func(p corev1.Pod) bool { return p.Name == r.Name })
	if i < 0 {
		// m04lab.sh waits 60 s for the Pod.
		if age := s.At.Sub(r.CreationTimestamp.Time); age >= 50*time.Second {
			return fmt.Sprintf("it has no Pod %v after its creation", age), nil
		}
		return "", nil
	}
	p := pods.Items[i]
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return s.candidateFailure(dir, c.LastTransitionTime.Time)
		}
	}
	age := s.At.Sub(p.CreationTimestamp.Time)
	if age < podWait {
		return "", nil
	}
	why := fmt.Sprintf("its Pod is not Ready %v after its creation", age)
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status != corev1.ConditionTrue {
			why += "; " + c.Message
		}
	}
	for _, c := range slices.Concat(p.Status.InitContainerStatuses, p.Status.ContainerStatuses) {
		if w := c.State.Waiting; w != nil {
			why += "; " + c.Name + ": " + w.Reason
			if imageLacks(w.Reason) {
				return "", errors.New(why)
			}
		}
	}
	return why, nil
}

// candidateFailure returns why the set of s.Relay, whose Pod is Ready since
// ready, is no candidate, by the SetAuthorities read after the stop.
func (s Stop) candidateFailure(dir string, ready time.Time) (string, error) {
	if s.Claim == "" {
		return "", errors.New("stopped.json lacks its claim")
	}
	if up := s.At.Sub(ready); up < candidateWait {
		return "", fmt.Errorf("its Pod was Ready for %v only", up)
	}
	var sets v1alpha1.SetAuthorityList
	if err := g2.ReadJSON(dir, "setauthorities.json", &sets); err != nil {
		return "", err
	}
	i := slices.IndexFunc(sets.Items, func(a v1alpha1.SetAuthority) bool { return a.Spec.ClaimUID == s.Claim })
	if i < 0 {
		var epochs v1alpha1.RelayEpochList
		if err := g2.ReadJSON(dir, "relayepochs.json", &epochs); err != nil {
			return "", err
		}
		if !slices.ContainsFunc(epochs.Items, func(e v1alpha1.RelayEpoch) bool { return e.Spec.ClaimUID == s.Claim }) {
			return "", errors.New("no RelayEpoch and no SetAuthority has its claim")
		}
		return "it has a RelayEpoch, but no SetAuthority has its claim", nil
	}
	a := sets.Items[i]
	// As candidate in hack/lab/lib.sh.
	if a.Spec.Candidate && a.Status.Revision >= a.Spec.Revision && a.Status.ReadBack == "Matched" {
		return "", errors.New("its set became a candidate after the wait")
	}
	return fmt.Sprintf("its SetAuthority has candidate %t, revision %d of %d applied and readBack %q", a.Spec.Candidate, a.Status.Revision, a.Spec.Revision, a.Status.ReadBack), nil
}
