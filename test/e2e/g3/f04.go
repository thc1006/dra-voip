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

package g3

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// coolingLimit is twice as long as dra-voip-node leaves a block Cooling.
const coolingLimit = time.Minute

// F04 judges the cooling variant of test/e2e/g3/f04.sh in dir with G1's
// cooling-inbound: the injector's RTP to relay-1's old port is the
// injection, made while relay-1's block cooled. If only the driver's own
// counter saw packets, the run fails. After an injection that the block's
// counter counted, a block that the record leaves Cooling fails the run
// only if the slice showed it Available or in use before the record was
// read, or still Cooling after coolingLimit, and voids it otherwise. One
// that the record quarantines fails it if the record or the slice then
// shows it Available or in use, whatever the injection did, and holds only
// if the slice last showed it Quarantined. One that the record has
// Available more than a second before its cooling time ended fails it too.
// A log of dra-voip-node or a list of the BlockQuarantines that was not read
// whole voids the run, unless what it still shows or the other files fail
// it.
//
// A run of f04late.sh, which has the calls first and new, is judged by
// f04Late.
func F04(dir string) ([]g1.Observation, error) {
	if _, err := os.Stat(filepath.Join(dir, "first")); err == nil {
		return []g1.Observation{f04Late(dir)}, nil
	}
	var claim resourceapi.ResourceClaim
	if err := readJSON(filepath.Join(dir, "claim-1.json"), &claim); err != nil {
		return nil, err
	}
	if claim.Status.Allocation == nil || len(claim.Status.Allocation.Devices.Results) != 1 {
		return nil, errors.New("claim-1.json: the claim has not one allocated device")
	}
	r := claim.Status.Allocation.Devices.Results[0]
	c := g1.Cooled{Block: r.Device, Reason: "CoolingInbound"}
	var quarantines v1alpha1.BlockQuarantineList
	unlisted := readList(filepath.Join(dir, "blockquarantines.json"), &quarantines)
	// The pool of a block is its node.
	for _, q := range quarantines.Items {
		if q.Spec.Node == r.Pool {
			c.Quarantines = append(c.Quarantines, q)
		}
	}
	for name, n := range map[string]*uint64{"counter-before.txt": &c.Before, "counter-after.txt": &c.After, "node-seen.txt": &c.Seen} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if _, err := fmt.Sscan(string(b), n); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	// The first packet's time is the injection's.
	var err error
	if c.Sent, err = firstSent(filepath.Join(dir, "injector.txt")); err != nil {
		return nil, err
	}
	log, err := os.ReadFile(filepath.Join(dir, "summary", "node-"+r.Pool+".log"))
	if err != nil {
		return nil, err
	}
	var cut error
	c.Record, cut = g1.ReadEvents(bytes.NewReader(log))
	var state string
	var from, to, record int64
	b, _ := os.ReadFile(filepath.Join(dir, "last-state.txt"))
	read, _ := os.ReadFile(filepath.Join(dir, "record-read.txt"))
	_, _ = fmt.Sscan(string(b), &state, &from, &to)
	_, _ = fmt.Sscan(string(read), &record)
	h := historyOf(c)
	if unlisted != nil && h.quarantined { // only the list has the reason
		c.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: c.Block, Reason: c.Reason}}}
	}
	after := h.cooling.UnixNano() < from && from <= to
	offered := after && slices.Contains([]string{"Available", "Prepared", "Starting", "Serving", "Draining"}, state)
	last := strings.TrimSpace(string(b))
	o := g1.CoolingInbound(c)
	var fails, voids []string
	if h.released != "" {
		fails = append(fails, fmt.Sprintf("the record has %s Quarantined, then %s", c.Block, h.released))
	}
	// The Cooling event comes a little after the time that the 30 s count from.
	if h.offered && h.cooled < coolingLimit/2-time.Second {
		fails = append(fails, fmt.Sprintf("%s was Available %s after Cooling began, before %s", c.Block, h.cooled, coolingLimit/2))
	}
	switch {
	case h.quarantined && offered:
		fails = append(fails, fmt.Sprintf("the record has %s Quarantined, and the slice showed it in use or Available: %q", c.Block, last))
	case o.Result == "holds" && (state != "Quarantined" || !after):
		voids = append(voids, fmt.Sprintf("the slice did not show %s Quarantined after Cooling began at %s: last state %q", c.Block, h.cooling.UTC(), last))
	case o.Result == "fail" && c.After > c.Before && !h.left && (!offered || to >= record) && (state != "Cooling" || time.Unix(0, from).Before(h.cooling.Add(coolingLimit))):
		o = g1.NewObservation(o.Kind, nil, []string{fmt.Sprintf("the record leaves %s Cooling since %s, and the slice did not show it Available or in use before the record's read at %q, nor Cooling %s later: last state %q",
			c.Block, h.cooling.UTC(), strings.TrimSpace(string(read)), coolingLimit, last)})
	}
	// A block cools for coolingLimit/2. One that the slice offers after an
	// injection this early was let out in spite of it, or before its time.
	early := offered && c.Sent.Before(h.cooling.Add(coolingLimit/2))
	if cut != nil && o.Result == "fail" && !h.left && !early && (state != "Cooling" || from <= c.Sent.UnixNano()) {
		o = g1.NewObservation(o.Kind, nil, []string{fmt.Sprintf("neither the record nor the slice shows that %s was still Cooling at the injection: last state %q", c.Block, last)})
	}
	if cut != nil {
		voids = append(voids, "dra-voip-node's log was not read whole: "+cut.Error())
	}
	if unlisted != nil {
		voids = append(voids, unlisted.Error())
	}
	if len(fails)+len(voids) > 0 {
		more := g1.NewObservation(o.Kind, fails, voids)
		if o.Result == "fail" {
			o.Reasons = append(o.Reasons, more.Reasons...)
		} else {
			more.Reasons = append(more.Reasons, o.Reasons...)
			o = more
		}
	}
	return []g1.Observation{o}, nil
}

// firstSent returns when the injector whose output is in file sent its
// first packet; a line is "sent SEQ TS UNIXNANO".
func firstSent(file string) (time.Time, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return time.Time{}, err
	}
	f := strings.Fields(string(b))
	if len(f) < 4 || f[0] != "sent" {
		return time.Time{}, fmt.Errorf("%s: no packet sent", filepath.Base(file))
	}
	ns, err := strconv.ParseInt(f[3], 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", filepath.Base(file), err)
	}
	return time.Unix(0, ns), nil
}

// history is what a record shows of a block from its first Cooling on:
// when that began, whether the block left it, whether it left it for
// Quarantined, and the state that it then left Quarantined for. If the
// block went from Cooling to Available, offered is set, and cooled is how
// long it was Cooling.
type history struct {
	cooling                    time.Time
	left, quarantined, offered bool
	cooled                     time.Duration
	released                   string
}

func historyOf(c g1.Cooled) (h history) {
	var began int64
	for _, e := range c.Record {
		var d struct{ Block, From, To string }
		if e.Kind != "block-state" || json.Unmarshal(e.Data, &d) != nil || d.Block != c.Block {
			continue
		}
		switch {
		case h.cooling.IsZero():
			if d.To == "Cooling" {
				h.cooling, began = time.Unix(0, e.Realtime), e.Boottime
			}
		case !h.left:
			h.left, h.quarantined = d.From == "Cooling", d.From == "Cooling" && d.To == "Quarantined"
			h.offered, h.cooled = d.From == "Cooling" && d.To == "Available", time.Duration(e.Boottime-began)
		case h.quarantined && h.released == "" && d.From == "Quarantined" && d.To != "Quarantined":
			h.released = d.To
		}
	}
	return h
}
