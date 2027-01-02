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
	"errors"
	"fmt"
	"slices"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// target is the block that a run reuses, and its node.
type target struct {
	Node  string `json:"node"`
	Block string `json:"block"`
}

// stamp is a time on the node's CLOCK_BOOTTIME, in ns.
type stamp struct {
	BootID   string `json:"bootID"`
	Boottime int64  `json:"boottime"`
}

// driver is a running dra-voip-node container on the node. RestartCount is
// how often its Pod started the container again.
type driver struct {
	PodUID       string `json:"podUID"`
	ContainerID  string `json:"containerID"`
	ImageID      string `json:"imageID"`
	RestartCount int32  `json:"restartCount"`
}

// sample is one read of the cluster. Sets were read after Start and before
// End, and the rest before Start.
type sample struct {
	Start   stamp                     `json:"start"`
	End     stamp                     `json:"end"`
	Drivers []driver                  `json:"drivers"`
	Epochs  v1alpha1.RelayEpochList   `json:"epochs"`
	Sets    v1alpha1.SetAuthorityList `json:"sets"`
}

// candidate reports whether e's relay was a candidate in Kamailio, as the
// executor read back.
func (s sample) candidate(e v1alpha1.RelayEpoch) bool {
	return slices.ContainsFunc(s.Sets.Items, func(a v1alpha1.SetAuthority) bool {
		return a.Spec.SetID == e.Spec.SetID && a.Spec.ClaimUID == e.Spec.ClaimUID && a.Spec.Epoch == e.Spec.Epoch &&
			a.Spec.Candidate && a.Spec.Available && !a.Spec.Disabled &&
			a.Status.ReadBack == "Matched" && a.Status.Term == a.Spec.Term && a.Status.Revision == a.Spec.Revision
	})
}

// epochs returns the RelayEpochs of t's block that s has.
func (t target) epochs(s sample) []v1alpha1.RelayEpoch {
	return slices.DeleteFunc(slices.Clone(s.Epochs.Items), func(e v1alpha1.RelayEpoch) bool { return e.Spec.Node != t.Node || e.Spec.Block != t.Block })
}

// holder returns the epoch of the relay that holds t's block in s, which
// must be a candidate.
func (t target) holder(s sample) (v1alpha1.RelayEpoch, error) {
	for _, e := range t.epochs(s) {
		if e.Status.Node.Phase == "Registrable" && s.candidate(e) {
			return e, nil
		}
	}
	return v1alpha1.RelayEpoch{}, fmt.Errorf("no relay on block %s of %s is a candidate", t.Block, t.Node)
}

// successor returns the one epoch of t's block that s has and first does
// not, if there is one.
func (t target) successor(first, s sample) (v1alpha1.RelayEpoch, bool, error) {
	before := t.epochs(first)
	later := slices.DeleteFunc(t.epochs(s), func(e v1alpha1.RelayEpoch) bool {
		return slices.ContainsFunc(before, func(b v1alpha1.RelayEpoch) bool { return b.Spec.Epoch == e.Spec.Epoch })
	})
	switch len(later) {
	case 0:
		return v1alpha1.RelayEpoch{}, false, nil
	case 1:
		return later[0], true, nil
	}
	return v1alpha1.RelayEpoch{}, false, fmt.Errorf("%d relays came to the block, want 1", len(later))
}

// swap is what the samples of a run show: relay Old gave its block to
// Next, which became a candidate after From and by To. Begin is the start
// of the first sample.
type swap struct {
	Old, Next       v1alpha1.RelayEpoch
	Begin, From, To stamp
}

// swap returns the swap of t's block in samples, the last of which must be
// the first with Next as a candidate. Calls on the block are an error.
func (t target) swap(samples []sample) (swap, error) {
	if len(samples) < 2 {
		return swap{}, errors.New("fewer than two samples")
	}
	old, err := t.holder(samples[0])
	if err != nil {
		return swap{}, err
	}
	last := len(samples) - 1
	next, ok, err := t.successor(samples[0], samples[last])
	if err != nil {
		return swap{}, err
	}
	if !ok || !samples[last].candidate(next) {
		return swap{}, errors.New("no next relay became a candidate")
	}
	if next.Spec.ClaimUID == old.Spec.ClaimUID {
		return swap{}, fmt.Errorf("claim %s holds the block again", old.Spec.ClaimUID)
	}
	prev := samples[0].Start
	for i, s := range samples {
		if s.Start.BootID != prev.BootID || s.End.BootID != prev.BootID {
			return swap{}, errors.New("the node booted again")
		}
		if s.Start.Boottime < prev.Boottime || s.End.Boottime < s.Start.Boottime {
			return swap{}, fmt.Errorf("sample %d is out of order", i+1)
		}
		prev = s.End
		for _, e := range t.epochs(s) {
			if len(e.Status.Node.OpenCallIDs) > 0 || e.Status.Kamailio.Dialogs > 0 {
				return swap{}, fmt.Errorf("sample %d has calls of claim %s", i+1, e.Spec.ClaimUID)
			}
		}
		if e, came, err := t.successor(samples[0], s); err != nil || came && e.Spec.Epoch != next.Spec.Epoch {
			return swap{}, fmt.Errorf("sample %d has another relay on the block", i+1)
		}
		if i < last && s.candidate(next) {
			return swap{}, fmt.Errorf("sample %d of %d already has the next relay as a candidate", i+1, len(samples))
		}
	}
	return swap{old, next, samples[0].Start, samples[last-1].Start, samples[last].End}, nil
}
