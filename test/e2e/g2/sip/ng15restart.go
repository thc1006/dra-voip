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

// Restart is the restart of a layer's one Pod, or of the container in it.
type Restart struct {
	Before, After corev1.Pod
	Deleted       time.Time // by the host's clock, which is the bridge capture's
	Check         func(s Restart, relay RelayLog, reinvite time.Time) error
}

// ReadNG15Restart judges NG15's variants node and controller as ReadM19
// does M19.
func ReadNG15Restart(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readRestarted(dir, sha, env, replaced)
}

// ReadNG15Pod judges the variant pod so, in which the relay's own Pod is
// deleted and drains.
func ReadNG15Pod(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readRestarted(dir, sha, env, draining)
}

// ReadNG15Kamailio judges the variant kamailio so, in which Kamailio's
// container restarts in its Pod.
func ReadNG15Kamailio(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readRestarted(dir, sha, env, restarted)
}

func readRestarted(dir, sha, env string, check func(Restart, RelayLog, time.Time) error) ([]g1.Observation, []string, error) {
	return readQueried(dir, sha, env, func(r Run, queries []Query) ([]g1.Observation, []string) {
		s := readRestart(dir, r.Unread)
		s.Check = check
		return NG15Restart(r, queries, readRelay(dir, r.Unread), s)
	})
}

// readRestart reads dir's restartFiles. unread gets why it cannot.
func readRestart(dir string, unread map[string]string) (s Restart) {
	for i, parse := range []func([]byte) error{onePod(&s.Before), onePod(&s.After), hostTime(&s.Deleted)} {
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

// hostTime parses the seconds that the driver's date printed into at.
func hostTime(at *time.Time) func([]byte) error {
	return func(b []byte) error {
		sec, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		*at = time.UnixMicro(int64(sec * 1e6))
		return err
	}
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

// NG15Restart judges M19's call when a layer restarted after the call began
// and before its first re-INVITE: RTPengine must roll both re-INVITEs back
// as in M19.
func NG15Restart(r Run, queries []Query, relay RelayLog, s Restart) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	obs, notes = r.rollbacks(kase, m13Length, queries, relay, rolledBack, "1")
	voids := r.unread(restartFiles...)
	if len(voids) == 0 {
		call, reinvite := r.offers()
		if err := s.Check(s, relay, reinvite); err != nil {
			voids = append(voids, err.Error())
		}
		if call.IsZero() || reinvite.IsZero() || !call.Before(s.Deleted) || !s.Deleted.Before(reinvite) {
			voids = append(voids, "the restart did not begin between the offers of the call and of its first re-INVITE")
		} else {
			notes = append(notes, fmt.Sprintf("the restart began %v before the first re-INVITE's offer", reinvite.Sub(s.Deleted)))
		}
	}
	return append(obs, g1.NewObservation(kase+"-restart", nil, voids)), notes
}

// replaced says why s does not show that a new Pod took over.
func replaced(s Restart, _ RelayLog, _ time.Time) error {
	if s.Before.UID == s.After.UID {
		return errors.New("the layer's Pod is the one from before the restart")
	}
	if !ready(s.After) {
		return errors.New("the layer's new Pod is not Ready")
	}
	return nil
}

// draining says why s and the relay's log do not show that the call kept the
// relay's deleted Pod, which drained before its first rollback.
func draining(s Restart, relay RelayLog, _ time.Time) error {
	i := container(s.After, "relay")
	switch {
	case s.Before.UID != s.After.UID:
		return errors.New("another Pod took the relay's place before the call's end")
	case s.Before.DeletionTimestamp != nil || s.After.DeletionTimestamp == nil:
		return errors.New("the relay's Pod was not deleted during the call")
	case i < 0 || s.After.Status.ContainerStatuses[i].State.Running == nil:
		return errors.New("the relay's container did not run until the call's end")
	}
	before, _, _ := strings.Cut(relay.Log, `msg="NG rollback"`)
	if !strings.Contains(before, `msg="drain requested"`) {
		return errors.New("the relay's log shows no drain before the first rollback")
	}
	return nil
}

// restarted says why s does not show that Kamailio's container restarted
// once in its Pod, before the first re-INVITE.
func restarted(s Restart, _ RelayLog, reinvite time.Time) error {
	if err := restartedOnce(s); err != nil {
		return err
	}
	if !s.After.Status.ContainerStatuses[container(s.After, "kamailio")].State.Running.StartedAt.Time.Before(reinvite) {
		return errors.New("the new container of Kamailio started after the first re-INVITE")
	}
	return nil
}

func restartedOnce(s Restart) error {
	i, j := container(s.Before, "kamailio"), container(s.After, "kamailio")
	if s.Before.UID != s.After.UID || i < 0 || j < 0 {
		return errors.New("the Pod of Kamailio is not the one from before the restart")
	}
	before, after := s.Before.Status.ContainerStatuses[i], s.After.Status.ContainerStatuses[j]
	switch {
	case after.RestartCount != before.RestartCount+1:
		return fmt.Errorf("the container of Kamailio restarted %d times, want once", after.RestartCount-before.RestartCount)
	case !ready(s.After) || after.State.Running == nil:
		return errors.New("the new Kamailio is not Ready")
	}
	return nil
}

// container returns where pod's status has the container name, or -1.
func container(pod corev1.Pod, name string) int {
	return slices.IndexFunc(pod.Status.ContainerStatuses, func(c corev1.ContainerStatus) bool { return c.Name == name })
}

func ready(pod corev1.Pod) bool {
	return slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
	})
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
