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
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// HeldCall is node-drain's other call, up until ua-c is told to end it.
var HeldCall = g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Minute}

// NodeDrain judges node-drain: one RelayDrain, for their node, drained both
// relays as noneLeft says, and HeldCall kept its media until ua-c was told at
// other/hang-up.txt to end it.
func NodeDrain(dir string) error {
	const name = "node-drain"
	return errors.Join(noneLeft(dir, name), heldUp(dir, name+"/other", name), drainedByNode(dir, name, name+"/other"))
}

// heldUp returns an error unless the relay in dir's directory name carried
// HeldCall, with its media, through its drain until hang-up.txt, which came
// at least around after the drain began and after that of first's relay ended.
func heldUp(dir, name, first string) error {
	c, err := readCarrier(dir, name)
	f, ferr := readCarrier(dir, first)
	at, terr := readTime(dir, name+"/hang-up.txt")
	if err := errors.Join(err, ferr, terr); err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	call := filepath.Join(dir, name, "call")
	caller, _, _, err := c.carried(call, HeldCall)
	errs := []error{err}
	if d, ok := wentTo(c.record, c.epoch, "Draining"); !ok || at.Sub(d) < around {
		errs = append(errs, fmt.Errorf("setup: block %s went to Draining at %s, not %v before the hang-up at %s",
			c.block.Name, d.Format(time.TimeOnly), around, at.Format(time.TimeOnly)))
	} else {
		errs = append(errs, steadyUntil(call, topology.G0a(), HeldCall, d, at))
	}
	if end, ok := wentTo(f.record, f.epoch, "Cleaning"); !ok || at.Before(end) {
		errs = append(errs, fmt.Errorf("setup: block %s went to Cleaning at %s, not before the hang-up at %s",
			f.block.Name, end.Format(time.TimeOnly), at.Format(time.TimeOnly)))
	}
	if bye, err := SentAt(caller, at, "BYE"); err != nil || bye.Before(at) {
		errs = append(errs, fmt.Errorf("%s sent its BYE at %s, %v, want one after the hang-up at %s",
			HeldCall.Caller, bye.Format(time.TimeOnly), err, at.Format(time.TimeOnly)))
	}
	return errors.Join(errs...)
}

// drainedByNode returns an error unless dir's directories a and b have two
// relays of one node and a RelayDrain names that node, but none names either
// relay.
func drainedByNode(dir, a, b string) error {
	var drains v1alpha1.RelayDrainList
	var epochs [2]v1alpha1.RelayEpoch
	err := errors.Join(ReadJSON(dir, "relaydrains.json", &drains),
		ReadJSON(dir, a+"/relayepoch.json", &epochs[0]), ReadJSON(dir, b+"/relayepoch.json", &epochs[1]))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	node := epochs[0].Spec.Node
	var errs []error
	if uid := epochs[0].Spec.PodUID; uid == epochs[1].Spec.PodUID {
		errs = append(errs, fmt.Errorf("setup: %s and %s have the relay of one Pod, of UID %q", a, b, uid))
	}
	if !slices.ContainsFunc(drains.Items, func(d v1alpha1.RelayDrain) bool { return d.Spec.Target.Node == node }) {
		errs = append(errs, fmt.Errorf("setup: no RelayDrain names node %s", node))
	}
	for _, re := range epochs {
		if re.Spec.Node != node {
			errs = append(errs, fmt.Errorf("setup: RelayEpoch %s is of node %s, not %s", re.Name, re.Spec.Node, node))
		}
		if slices.ContainsFunc(drains.Items, func(d v1alpha1.RelayDrain) bool { return d.Spec.Target.Relay.UID == re.Spec.PodUID }) {
			errs = append(errs, fmt.Errorf("setup: a RelayDrain names the relay of RelayEpoch %s", re.Name))
		}
	}
	return errors.Join(errs...)
}
