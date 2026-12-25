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
	"path/filepath"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// afterReplay is how long call c must run after the last replayed request.
const afterReplay = 5 * time.Second

// callUnaffected judges m12-c-unaffected from the start of the replay row
// to that of row 20, on the bridge capture, which has the clock of
// steps.txt: call has no SIP request but an ACK, so its SDP stands too.
// Over the whole run C has one RelayEpoch epoch and one container of its
// relay. A capture with holes voids.
func callUnaffected(dir string, h Handover, call string, rs []replay) g1.Observation {
	fails, voids := sameRelay(dir, h.New)
	f, v, err := replayWindow(dir, call, rs)
	if err != nil {
		v = append(v, fmt.Sprintf("call c is not judged: %v", g0a.MaskText(dir, err.Error())))
	}
	return g1.NewObservation("m12-c-unaffected", append(fails, f...), append(voids, v...))
}

// sameRelay judges that claim had one epoch and relay-c one container.
func sameRelay(dir, claim string) (fails, voids []string) {
	epochs, containers := map[string]bool{}, map[string]bool{}
	res, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "watch-relayepochs.json"))
	pods, perr := g1.Watched[corev1.Pod](filepath.Join(dir, "watch-pods-voip-ns2.json"))
	for _, e := range []error{err, perr} {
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

// replayWindow judges call's SIP in the bridge capture between the starts
// of the replay row and row 20.
func replayWindow(dir, call string, rs []replay) (fails, voids []string, err error) {
	steps, at, err := stepTimes(dir)
	if err != nil {
		return nil, nil, err
	}
	i, j := slices.Index(steps, "row replay"), slices.Index(steps, "row 20")
	if i < 0 || j < i {
		return nil, nil, errors.New("steps.txt has no replay row before row 20")
	}
	in := lab.Window{From: at[i], To: at[j]}
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture", "bridge.pcap"))
	if err != nil {
		return nil, nil, err
	}
	_, voids = captureHoles(dir, "bridge", st)
	udps = slices.DeleteFunc(udps, func(u capture.UDP) bool { return u.At.Before(in.From) || !u.At.Before(in.To) })

	var last time.Time
	for _, u := range udps {
		if slices.ContainsFunc(rs, func(r replay) bool { return string(r.Sent) == string(u.Payload) }) {
			last = u.At
		}
		m, err := sipmsg.Parse(u.Payload)
		if why := fmt.Sprintf("call c had the request %s during the replay", m.Method); err == nil && m.IsRequest && m.CallID == call && m.Method != "ACK" && !slices.Contains(fails, why) {
			fails = append(fails, why)
		}
	}
	if last.IsZero() || in.To.Sub(last) < afterReplay {
		voids = append(voids, fmt.Sprintf("the bridge capture does not show %v of call c after a replayed request", afterReplay))
	}
	return fails, voids, nil
}
