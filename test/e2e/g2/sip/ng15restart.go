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
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// restartFiles are what the driver keeps of a Restart, in the order of its fields.
var restartFiles = []string{"restart/before.json", "restart/after.json", "restart/deleted-at.txt"}

// Restart is the restart of a layer's one Pod.
type Restart struct {
	Before, After corev1.Pod
	Deleted       time.Time // by the host's clock, which is the bridge capture's
}

// ReadNG15Restart judges NG15's variants node and controller as ReadM19
// does M19.
func ReadNG15Restart(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		return NG15Restart(r, queries, readRelay(dir, r.Unread), readRestart(dir, r.Unread))
	})
}

// readRestart reads dir's restartFiles. unread gets why it cannot.
func readRestart(dir string, unread map[string]string) (s Restart) {
	for i, parse := range []func([]byte) error{onePod(&s.Before), onePod(&s.After), func(b []byte) error {
		sec, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		s.Deleted = time.UnixMicro(int64(sec * 1e6))
		return err
	}} {
		b, err := os.ReadFile(filepath.Join(dir, restartFiles[i]))
		if err == nil {
			err = parse(b)
		}
		if err != nil {
			unread[restartFiles[i]] = g0a.MaskText(dir, err.Error())
		}
	}
	return s
}

// onePod parses a list of one Pod into pod.
func onePod(pod *corev1.Pod) func([]byte) error {
	return func(b []byte) error {
		var l corev1.PodList
		if err := json.Unmarshal(b, &l); err != nil {
			return err
		}
		if len(l.Items) != 1 {
			return fmt.Errorf("%d Pods, want 1", len(l.Items))
		}
		*pod = l.Items[0]
		return nil
	}
}

// NG15Restart judges M19's call when a layer that is not in the path of NG
// restarted after the call began and before its first re-INVITE: RTPengine
// must roll both re-INVITEs back as in M19.
func NG15Restart(r Run, queries []Query, relay RelayLog, s Restart) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	obs, notes = r.rollbacks(kase, queries, relay, rolledBack, "1")
	voids := r.unread(restartFiles...)
	if len(voids) == 0 {
		if err := s.check(); err != nil {
			voids = append(voids, err.Error())
		}
		call, reinvite := r.offers()
		if call.IsZero() || reinvite.IsZero() || !call.Before(s.Deleted) || !s.Deleted.Before(reinvite) {
			voids = append(voids, "the restart did not begin between the offers of the call and of its first re-INVITE")
		} else {
			notes = append(notes, fmt.Sprintf("the restart began %v before the first re-INVITE's offer", reinvite.Sub(s.Deleted)))
		}
	}
	return append(obs, g1.NewObservation(kase+"-restart", nil, voids)), notes
}

// check says why s does not show that a new Pod took over.
func (s Restart) check() error {
	if s.Before.UID == s.After.UID {
		return errors.New("the layer's Pod is the one from before the restart")
	}
	if !slices.ContainsFunc(s.After.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	}) {
		return errors.New("the layer's new Pod is not Ready")
	}
	return nil
}

// offers returns when the bridge capture shows Kamailio's first offer of the
// call to the relay and that of ua-a's first re-INVITE, zero if it does not.
func (r Run) offers() (call, reinvite time.Time) {
	_, cs, c := r.setUp(m13Length)
	reqs, _ := requests(r.Bridge, r.Topology.Kamailio.IP, netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort), c.ID)
	for _, q := range reqs {
		switch {
		case ngString(q, "command") != "offer":
		case call.IsZero():
			call = q.At
		case len(cs) > 0 && reinvite.IsZero() && strings.HasPrefix(ngString(q, "dra-request-id"), requestPrefix(c.ID, cs[0])):
			reinvite = q.At
		}
	}
	return call, reinvite
}
