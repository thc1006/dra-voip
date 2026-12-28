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

package x04

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// afterReplay is how long call c must run after the last replayed request.
const afterReplay = 5 * time.Second

// callUnaffected judges m12-c-unaffected on the bridge capture, which has
// the clock of steps.txt: call was answered before the replay row and has
// no BYE before row 20, nor from the replay row on another SIP request but
// an ACK, so its SDP stands too. Over the whole run C has one RelayEpoch
// epoch and one container of its relay. A capture with holes voids, and so
// does a watch that stopped early. So does cut, why rs may not be all.
// Without call, only C's relay is judged.
func callUnaffected(dir string, h Handover, call string, rs []replay, cut []string) g1.Observation {
	fails, voids := sameRelay(dir, h.New)
	if call == "" {
		return g1.NewObservation("m12-c-unaffected", fails, append(voids, noCall))
	}
	f, v, err := replayWindow(dir, call, rs)
	if err != nil {
		v = append(v, fmt.Sprintf("call c is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	return g1.NewObservation("m12-c-unaffected", append(fails, f...), slices.Concat(voids, v, cut))
}

// sameRelay judges that claim had one epoch and relay-c one container.
func sameRelay(dir, claim string) (fails, voids []string) {
	epochs, containers := map[string]bool{}, map[string]bool{}
	res, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	pods, perr := g1.Watched[corev1.Pod](filepath.Join(dir, "watch-pods-voip-ns2.json"))
	_, werr := os.Stat(filepath.Join(dir, "watch-relayepochs.whole"))
	_, wperr := os.Stat(filepath.Join(dir, "watch-pods-voip-ns2.whole"))
	for _, e := range []error{err, perr, werr, wperr} {
		if e != nil {
			voids = append(voids, fmt.Sprintf("C's relay is not judged: %v", g0a.MaskText(dir, e.Error())))
		}
	}
	for _, re := range res {
		if re.Spec.ClaimUID == claim {
			epochs[re.Spec.Epoch] = true
		}
	}
	for _, p := range pods {
		for _, c := range p.Status.ContainerStatuses {
			if p.Name == "relay-c" && c.ContainerID != "" {
				containers[c.ContainerID] = true
			}
		}
	}
	for what, ids := range map[string]map[string]bool{"epoch": epochs, "container": containers} {
		switch {
		case len(ids) == 0:
			voids = append(voids, "the watches show no "+what+" of C's relay")
		case len(ids) > 1:
			fails = append(fails, fmt.Sprintf("C's relay had more than one %s: %q", what, slices.Sorted(maps.Keys(ids))))
		}
	}
	slices.Sort(fails)
	slices.Sort(voids)
	return fails, voids
}

// replayTime is the time from the start of the replay row to that of row
// 20, which ends call c. An error says why one is missing, and is zero,
// or that a line of steps.txt cannot be read.
func replayTime(dir string) (in lab.Window, err error) {
	steps, at, err := stepTimes(dir)
	i, j := slices.Index(steps, "row replay"), slices.Index(steps, "row 20")
	if i >= 0 {
		in.From = at[i]
	}
	if i >= 0 && j > i {
		in.To = at[j]
	} else {
		err = errors.Join(err, errors.New("steps.txt has no replay row before row 20"))
	}
	return in, err
}

// callHeard judges m12-c-audio: both UAs of call c hear each other from
// the start of the replay row to resumeEdge before row 20. It does not
// hold when one of them paused its sending from resumeEdge before the
// replay row to row 20, as hear then leaves out a part of that time, or
// when the clocks of the UAs and of steps.txt may be further apart than
// that, or clocks.txt does not tell. Without a row 20, what they heard while both sent is judged.
func callHeard(dir string) g1.Observation {
	e := readEars(dir, "replay")
	in, err := replayTime(dir)
	if err != nil {
		e.voids = append(e.voids, g0a.MaskText(dir, err.Error()))
	}
	if in.From.IsZero() {
		return g1.NewObservation("m12-c-audio", nil, e.voids)
	}
	if in.To.IsZero() {
		in.To = overlap(e.sides["c"], e.sides["c"]).To
	}
	switch d, known := clockDiff(dir); {
	case d > resumeEdge:
		e.voids = append(e.voids, fmt.Sprintf("the clocks of the UAs and the driver may differ by %v", d))
	case !known:
		e.voids = append(e.voids, "clocks.txt does not show how far the clocks of the UAs and the driver differ")
	}
	in.From = in.From.Add(-resumeEdge)
	for _, s := range e.sides["c"] {
		if !slices.ContainsFunc(talks(s.Out), func(w lab.Window) bool {
			return !w.From.After(in.From) && !w.To.Before(in.To)
		}) {
			e.voids = append(e.voids, fmt.Sprintf("%s did not send throughout the replay", s.from))
		}
	}
	e.hear("c", in)
	return g1.NewObservation("m12-c-audio", e.fails, e.voids)
}

// replayWindow judges call's SIP in the bridge capture before the start of
// row 20. From that of the replay row on, only an ACK may come.
func replayWindow(dir, call string, rs []replay) (fails, voids []string, err error) {
	in, broken := replayTime(dir)
	if in.To.IsZero() {
		return nil, nil, broken
	}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	_, voids = g2.CaptureHoles(dir, "bridge", st)
	sipPort := uint16(topology.G0b().SIPPort)
	answered := false
	var last time.Time
	for _, u := range udps {
		if !u.At.Before(in.To) {
			break
		}
		replaying := !u.At.Before(in.From)
		if replaying && slices.ContainsFunc(rs, func(r replay) bool { return string(r.Sent) == string(u.Payload) }) {
			last = u.At
		}
		m, err := sipmsg.Parse(u.Payload)
		why := ""
		switch {
		case err != nil && !errors.Is(err, sipmsg.ErrKeepAlive) && (u.Src.Port() == sipPort || u.Dst.Port() == sipPort):
			voids = append(voids, fmt.Sprintf("a SIP message at %s cannot be read: %v", u.At.Format("15:04:05.000"), err))
		case err != nil || m.CallID != call:
		case !replaying && m.Status/100 == 2 && m.CSeqMethod == "INVITE":
			answered = true
		case replaying && m.IsRequest && m.Method != "ACK":
			why = fmt.Sprintf("call c had the request %s during the replay", m.Method)
		case m.IsRequest && m.Method == "BYE":
			why = "call c had a BYE before the replay"
		}
		if why != "" && !slices.Contains(fails, why) {
			fails = append(fails, why)
		}
	}
	if !answered {
		voids = append(voids, "the bridge capture does not show call c answered before the replay")
	}
	if last.IsZero() || in.To.Sub(last) < afterReplay {
		voids = append(voids, fmt.Sprintf("the bridge capture does not show %v from the last replayed request to row 20", afterReplay))
	}
	return fails, voids, broken
}
