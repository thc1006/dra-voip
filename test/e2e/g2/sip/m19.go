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

package sip

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// rollbackCall is what g2.cfg puts before the Call-ID of a rollback.
const rollbackCall = "dra-rollback:"

// RelayLog is what a rollback's judge reads of the call's relay: the image
// that its container relay runs and that container's log.
type RelayLog struct {
	Image string
	Log   string
}

var (
	epochLine    = regexp.MustCompile(`(?m)^time=\S+ level=INFO msg="holding an epoch" .*\bepoch=(\S+)$`)
	rollbackLine = regexp.MustCompile(`(?m)^time=\S+ level=INFO msg="NG rollback" request=(\S+) rolled-back=(\S+) rtt=(\S+)$`)
)

// ReadM19 judges M19 as ReadM13 does M13, with the relay's Pod and log.
func ReadM19(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return M19(r, queries, readRelay(dir, r.Unread))
	})
}

// readRelay reads dir's relay-pod.json and relay.log. unread gets why it
// cannot.
func readRelay(dir string, unread map[string]string) RelayLog {
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(b) == 0 {
			unread[name] = "missing or empty"
		}
		return b
	}
	l := RelayLog{Log: string(read("relay.log"))}
	var pod corev1.Pod
	if b := read("relay-pod.json"); len(b) > 0 {
		if err := json.Unmarshal(b, &pod); err != nil {
			unread["relay-pod.json"] = g0a.MaskText(dir, err.Error())
			return l
		}
		i := slices.IndexFunc(pod.Spec.Containers, func(c corev1.Container) bool { return c.Name == "relay" })
		if i < 0 {
			unread["relay-pod.json"] = "no container relay"
			return l
		}
		l.Image = pod.Spec.Containers[i].Image
	}
	return l
}

// M19 judges a run of M13's variant refuse in which Kamailio asks the
// relay, with RTPengine 26.3, to roll each refused re-INVITE back. relay
// is the relay's image and log.
func M19(r Run, queries []Query, relay RelayLog) (obs []g1.Observation, notes []string) {
	unread := r.unread("relay-pod.json")
	if len(unread) == 0 && !strings.Contains(relay.Image, "/rtpengine-26.3") {
		return r.otherImage(queries, fmt.Sprintf("the relay ran the image %q, not RTPengine 26.3", relay.Image))
	}
	obs, notes = r.refusals("m19", m13Codes, queries, rolledBack)
	r = r.untilStop(m13Length)
	_, cs, c := r.setUp(m13Length)
	gate, missing, voids, logged := relay.rollbacks(c.ID, c.Keys["dra-relay-epoch"], cs)
	voids = append(voids, r.unread("relay.log")...)
	if r.Stopped != "" {
		voids = append(voids, r.Stopped)
	}
	if len(voids) > 0 {
		voids = append(voids, missing...)
	} else {
		gate = append(gate, missing...)
	}
	obs = append(obs, g1.NewObservation("m19-gate", gate, voids), g1.NewObservation("m19-image", nil, unread))
	return obs, slices.Concat(notes, logged)
}

// otherImage judges M19 when, as why says, the relay had no RTPengine 26.3
// to roll back: all but how the re-INVITEs were undone.
func (r Run) otherImage(queries []Query, why string) (obs []g1.Observation, notes []string) {
	obs, notes = r.refusals("m19", m13Codes, queries, func([]ngstream.Message, string, []uint32, []uint32) (_, _, _ []string) { return nil, nil, nil })
	for i, o := range obs {
		if o.Kind == "m19-ng" && o.Result == "holds" {
			obs[i] = g1.NewObservation(o.Kind, nil, []string{why})
		}
	}
	return append(obs, g1.NewObservation("m19-gate", nil, []string{why}), g1.NewObservation("m19-image", nil, []string{why})), notes
}

// rolledBack returns why reqs, the NG requests of call callID to its relay,
// do not hold after the offer of each re-INVITE cs, which must have the flag
// track-state, a rollback of it, or that they hold a restore. missing names
// the requests that reqs lacks.
func rolledBack(reqs []ngstream.Message, callID string, cs, _ []uint32) (fails, missing, notes []string) {
	for _, c := range cs {
		prefix := requestPrefix(callID, c)
		find := func(cmd, suffix string) int {
			return slices.IndexFunc(reqs, func(r ngstream.Message) bool {
				id := ngString(r, "dra-request-id")
				return ngString(r, "command") == cmd && strings.HasPrefix(id, prefix) && strings.HasSuffix(id, suffix)
			})
		}
		offer, rollback := find("offer", "-ro"), find("query", "-rb")
		if offer < 0 {
			missing = append(missing, fmt.Sprintf("re-INVITE %d: no offer %s...-ro", c, prefix))
		} else if flags, _ := reqs[offer].Value["flags"].([]any); !slices.Contains(flags, any("track-state")) {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: its offer has no flag track-state", c))
		}
		switch {
		case rollback < 0:
			missing = append(missing, fmt.Sprintf("re-INVITE %d: no query %s...-rb", c, prefix))
		case rollback < offer:
			fails = append(fails, fmt.Sprintf("re-INVITE %d: the rollback came before its offer", c))
		case offer >= 0:
			notes = append(notes, fmt.Sprintf("re-INVITE %d: %v from its offer to the rollback", c, reqs[rollback].At.Sub(reqs[offer].At)))
		}
		if find("offer", "-xo") >= 0 || find("answer", "-xa") >= 0 {
			fails = append(fails, fmt.Sprintf("re-INVITE %d: Kamailio restored the call's last exchange", c))
		}
	}
	return fails, missing, notes
}

// rollbacks returns why the gate's log shows a rollback of a re-INVITE cs of
// call callID that failed or came twice, and in missing which have none.
// voids says why the log may lack one: it is not all of that of the process
// that held epoch. notes has each round trip and the relay's counts.
func (l RelayLog) rollbacks(callID, epoch string, cs []uint32) (fails, missing, voids, notes []string) {
	if epoch == "" {
		voids = append(voids, "the epoch of the call's relay is not known")
	}
	if len(cs) == 0 {
		voids = append(voids, "no re-INVITE of ua-a is known")
	}
	if err := g1.LogCut([]byte(l.Log)); err != nil {
		voids = append(voids, "the relay's log: "+err.Error())
	}
	if m := epochLine.FindStringSubmatch(l.Log); epoch != "" && (m == nil || m[1] != epoch) {
		voids = append(voids, "the relay's log does not begin with the call's epoch "+epoch)
	}
	n := map[string]int{}
	lines := rollbackLine.FindAllStringSubmatch(l.Log, -1)
	for _, m := range lines {
		n[m[2]]++
	}
	for _, c := range cs {
		found := false
		for _, m := range lines {
			if !strings.HasPrefix(m[1], requestPrefix(callID, c)) {
				continue
			}
			if m[2] != "1" {
				fails = append(fails, fmt.Sprintf("re-INVITE %d: RTPengine replied rolled-back %s", c, m[2]))
			}
			if found {
				fails = append(fails, fmt.Sprintf("re-INVITE %d: the gate sent a second rollback", c))
			}
			found = true
			notes = append(notes, fmt.Sprintf("re-INVITE %d: rolled-back %s in %s", c, m[2], m[3]))
		}
		if !found {
			missing = append(missing, fmt.Sprintf("the gate logged no rollback of re-INVITE %d", c))
		}
	}
	notes = append(notes, fmt.Sprintf("the relay's rollbacks: %d with rolled-back 1, %d with 0", n["1"], n["0"]))
	return fails, missing, voids, notes
}
