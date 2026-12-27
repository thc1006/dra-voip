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
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// RestartCall is the call of kamailio-restart, in dialog while Kamailio's
// container restarts.
var RestartCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 60 * time.Second}

// KamailioRestart judges kamailio-restart: after the restart at
// restart.txt each INVITE of the probe got 503 until the executor opened
// Kamailio in its new incarnation, and one was let through after that; the
// call in dialog kept its media, and a call placed at the end went through.
func KamailioRestart(dir string) error {
	const name = "kamailio-restart"
	c, err := readCarrier(dir, name)
	at, terr := readTime(dir, name+"/restart.txt")
	var before, after v1alpha1.ControlTerm
	var evs corev1.EventList
	probe, perr := os.ReadFile(filepath.Join(dir, name, "probe.jsonl"))
	err = errors.Join(err, terr, perr, ReadJSON(dir, name+"/controlterm-before.json", &before),
		ReadJSON(dir, name+"/controlterm-after.json", &after), ReadJSON(dir, name+"/events.json", &evs))
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	err = notReady(probe, before.Status, after.Status, evs.Items)
	call, second := filepath.Join(dir, name, "call"), filepath.Join(dir, name, "call-after")
	_, _, _, cerr := c.carried(call, RestartCall)
	_, _, _, serr := c.carried(second, NewCall)
	return errors.Join(err, cerr, Heard(call, topology.G0a(), RestartCall), Steady(call, topology.G0a(), RestartCall, at),
		serr, Heard(second, topology.G0a(), NewCall))
}

// openedLate is how much later than Kamailio opened its Event may say.
const openedLate = 500 * time.Millisecond

// notReady returns an error unless probe, the answers a line each that a
// new Kamailio gave, starts with the 503 of a closed gate, and the first
// other one came once the executor had opened Kamailio in after's
// incarnation, by its Event in evs, and is the 486 of the probe itself. From
// the first one answered on, each INVITE has its line and an answer.
func notReady(probe []byte, before, after v1alpha1.ControlTermStatus, evs []corev1.Event) error {
	if after.Incarnation == "" || after.Incarnation == before.Incarnation {
		return fmt.Errorf("setup: Kamailio's incarnation is %q after the restart and was %q", after.Incarnation, before.Incarnation)
	}
	var opened time.Time
	for _, e := range evs {
		if e.Reason == "Opened" && strings.HasSuffix(e.Message, " "+after.Incarnation) {
			opened = e.FirstTimestamp.UTC()
		}
	}
	if opened.IsZero() {
		return fmt.Errorf("no Event says that the executor opened Kamailio in incarnation %s", after.Incarnation)
	}
	closed, through := false, false
	var first, last, lines int
	for l := range bytes.Lines(probe) {
		var a sipua.Answer
		if err := json.Unmarshal(l, &a); err != nil {
			return fmt.Errorf("setup: probe.jsonl: %w", err)
		}
		if first == 0 {
			first = a.N
		}
		if a.N >= first {
			last, lines = max(last, a.N), lines+1
		}
		switch {
		case a.Status == 0:
			return fmt.Errorf("the INVITE sent at %s got no answer", a.Sent.Format("15:04:05.000"))
		case through:
			continue
		// "503 No Relay" is of an open gate with no set.
		case a.Status == 503 && a.Reason == "Not Ready":
			closed = true
			continue
		case !closed:
			return fmt.Errorf("the first answer after the restart, at %s, was %d %s, want 503 Not Ready", a.At.Format(time.TimeOnly), a.Status, a.Reason)
		case a.At.Before(opened.Add(-openedLate)):
			return fmt.Errorf("an INVITE got %d %s at %s, before the executor opened Kamailio at %s",
				a.Status, a.Reason, a.At.Format("15:04:05.000"), opened.Format(time.TimeOnly))
		case a.Status != 486:
			return fmt.Errorf("the first INVITE after Kamailio opened got %d %s, want the callee's 486", a.Status, a.Reason)
		}
		through = true
	}
	if first == 0 || lines != last-first+1 {
		return fmt.Errorf("setup: probe.jsonl has %d of the INVITEs %d to %d", lines, first, last)
	}
	if !through {
		return errors.New("no INVITE got through after the restart")
	}
	return nil
}
