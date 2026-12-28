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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"
	"k8s.io/apimachinery/pkg/api/equality"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// Margin is how long before the addition and after block 2's Available
// the items of call A must already and still be the same.
const Margin = 5 * time.Second

// maxGap is the longest time between two samples of call A's items.
const maxGap = 2 * time.Second

// Sample is the driver's read, once a second, of what call A must keep:
// relay-1's device, the SHA-256 of its endpoint.json, its RelayEpoch's
// Claim UID, epoch and phase, and block 1's SetAuthority.
type Sample struct {
	At          float64 `json:"at"` // Unix seconds
	Device      string  `json:"device"`
	EndpointSHA string  `json:"endpointSHA"`
	ClaimUID    string  `json:"claimUID"`
	Epoch       string  `json:"epoch"`
	Phase       string  `json:"phase"`
	SetClaimUID string  `json:"setClaimUID"`
	SetEpoch    string  `json:"setEpoch"`
	SetMember   string  `json:"setMember"`
}

// ReadSamples reads b's samples, one a line. It leaves out, and names in its
// error, a line that it cannot read.
func ReadSamples(b []byte) ([]Sample, error) {
	var out []Sample
	var errs []error
	for i, l := range slices.Collect(bytes.Lines(b)) {
		var s Sample
		if err := json.Unmarshal(l, &s); err != nil {
			errs = append(errs, fmt.Errorf("sample %d: %w", i+1, err))
			continue
		}
		out = append(out, s)
	}
	return out, errors.Join(errs...)
}

// Kept returns an error unless the samples from Margin before add to
// Margin after av are all equal, hold every item, name device and claim,
// and have relay-1 Registrable. The samples, with one before and one after
// that window, must cover it with no gap over 2 s, and none may be older
// than the one before it; otherwise the evidence is missing and the run
// void.
func Kept(samples []Sample, add, av time.Time, device, claim string) error {
	from, to := add.Add(-Margin), av.Add(Margin)
	var near []Sample
	for _, s := range samples {
		if at := unix(s.At); !at.Before(from.Add(-maxGap)) && !at.After(to.Add(maxGap)) {
			near = append(near, s)
		}
	}
	if len(near) == 0 || unix(near[0].At).After(from) || unix(near[len(near)-1].At).Before(to) {
		return fmt.Errorf("the samples do not cover %s to %s: %w", clock(from), clock(to), ErrVoid)
	}
	var in []Sample
	for _, s := range near {
		if at := unix(s.At); !at.Before(from) && !at.After(to) {
			in = append(in, s)
		}
	}
	var errs, gaps []error
	for i, s := range near {
		if i > 0 && unix(s.At).Sub(unix(near[i-1].At)) > maxGap {
			gaps = append(gaps, fmt.Errorf("no sample from %s to %s", clock(unix(near[i-1].At)), clock(unix(s.At))))
		}
	}
	for i := 1; i < len(samples); i++ {
		if was, now := samples[i-1].At, samples[i].At; now < was {
			gaps = append(gaps, fmt.Errorf("the driver's clock went back from %s to %s", clock(unix(was)), clock(unix(now))))
		}
	}
	for _, s := range in {
		if s.Device != device || s.ClaimUID != claim {
			errs = append(errs, fmt.Errorf("at %s call A had device %s of claim %s, want %s of %s", clock(unix(s.At)), s.Device, s.ClaimUID, device, claim))
		}
		if absent(s) {
			errs = append(errs, fmt.Errorf("at %s call A lacked an item: %+v", clock(unix(s.At)), s))
		}
		was, now := in[0], s
		was.At, now.At = 0, 0
		if now != was {
			errs = append(errs, fmt.Errorf("at %s call A's items were %+v, at %s %+v", clock(unix(in[0].At)), was, clock(unix(s.At)), now))
		}
		if s.Phase != "Registrable" {
			errs = append(errs, fmt.Errorf("at %s relay-1 was %q, want Registrable", clock(unix(s.At)), s.Phase))
		}
	}
	if len(errs) == 0 && len(gaps) > 0 {
		return fmt.Errorf("%w: %w", errors.Join(gaps...), ErrVoid)
	}
	return errors.Join(errs...)
}

// absent reports whether s lacks an item, empty or written as absent.
func absent(s Sample) bool {
	for _, v := range []string{s.Device, s.EndpointSHA, s.ClaimUID, s.Epoch, s.Phase, s.SetClaimUID, s.SetEpoch, s.SetMember} {
		if v == "" || v == "absent" {
			return true
		}
	}
	return false
}

// Unmoved returns an error unless the pjsua logs of call A, the caller's
// and the callee's, written around ref, each hold one offer and one answer
// of the call: one INVITE CSeq, one 200 with SDP and no UPDATE, so no
// re-INVITE or UPDATE moved its SDP endpoint. Of logs that are not whole
// it judges only what they show: an UPDATE, a second offer or answer.
func Unmoved(caller, callee []byte, ref time.Time, whole bool) error {
	sides, err := g2.ReadSides(bytes.NewReader(caller), bytes.NewReader(callee))
	if err != nil && whole {
		return err
	}
	if sides.CallID == "" {
		return nil
	}
	var errs []error
	for _, side := range []struct {
		ua  string
		log []byte
	}{{CallA.Caller, caller}, {CallA.Callee, callee}} {
		lines, err := pjlog.Parse(bytes.NewReader(side.log), ref)
		if err != nil && whole {
			return err
		}
		offers, answers := map[uint32]bool{}, map[uint32]bool{}
		for _, l := range pjlog.SIPMessages(lines) {
			// pjsua logs the CRLF of a datagram as a newline.
			m, err := sipmsg.Parse([]byte(strings.ReplaceAll(l.Text, "\n", "\r\n")))
			switch {
			case err != nil || m.CallID != sides.CallID:
			case m.IsRequest && m.Method == "UPDATE":
				errs = append(errs, fmt.Errorf("%s's log has an UPDATE of call A", side.ua))
			case m.IsRequest && m.Method == "INVITE":
				offers[m.CSeqNum] = true
			case m.Status == 200 && m.CSeqMethod == "INVITE" && len(m.Body) > 0:
				answers[m.CSeqNum] = true
			}
		}
		if len(offers) > 1 || len(answers) > 1 || whole && (len(offers) == 0 || len(answers) == 0) {
			errs = append(errs, fmt.Errorf("%s's log has %d INVITEs and %d answers of call A, want one each", side.ua, len(offers), len(answers)))
		}
	}
	return errors.Join(errs...)
}

// Gained returns an error unless the devices of after, the slices after
// the addition, are those of before plus block2 alone, and the devices of
// kept have the taints they had: a Serving block has one.
func Gained(before, after []resourceapi.ResourceSlice, block2 string, kept ...string) error {
	was, now := devices(before), devices(after)
	var errs []error
	for name := range was {
		if _, ok := now[name]; !ok {
			errs = append(errs, fmt.Errorf("device %s is gone after the addition", name))
		}
	}
	added := slices.DeleteFunc(slices.Sorted(maps.Keys(now)), func(n string) bool { _, ok := was[n]; return ok })
	if !slices.Equal(added, []string{block2}) {
		errs = append(errs, fmt.Errorf("the addition added devices %v, want %s alone", added, block2))
	}
	for _, k := range kept {
		if b, a := was[k].Taints, now[k].Taints; !equality.Semantic.DeepEqual(b, a) {
			errs = append(errs, fmt.Errorf("device %s had taints %v before the addition, %v after", k, b, a))
		}
	}
	return errors.Join(errs...)
}

func devices(ss []resourceapi.ResourceSlice) map[string]resourceapi.Device {
	out := map[string]resourceapi.Device{}
	for _, s := range ss {
		for _, d := range s.Spec.Devices {
			out[d.Name] = d
		}
	}
	return out
}
