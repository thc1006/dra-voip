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
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// Kill is the driver's record of the kill of a process of the call's relay,
// which it asked for at From and knew done at To, by the host's clock, the
// bridge capture's. Alive says that the process was there until then. With
// Held the gate instead held RTPengine's reply to the rollback past its
// drain, which ends the relay, and Alive says that it did.
type Kill struct {
	Comm     string    `json:"comm"`
	Alive    bool      `json:"alive"`
	Held     bool      `json:"-"`
	From, To time.Time `json:"-"`
}

const (
	killFile      = "kill.json"
	killTimesFile = "kill-times.txt"
	kamailioLog   = "kamailio.log"
	hitsFile      = "fault-hits.log"
)

// files are those that k comes from.
func (k Kill) files() []string {
	if k.Held {
		return []string{hitsFile}
	}
	return []string{killFile, killTimesFile}
}

// ReadNG15Killed judges NG15's variants rtpengine and gate in dir, with the
// kill and Kamailio's log.
func ReadNG15Killed(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readKilled(dir, sha, env, false)
}

// ReadNG15PastDrain judges NG15's variant past-drain in dir as those, with
// the relay's fault hits in place of a kill.
func ReadNG15PastDrain(dir, sha, env string) ([]g1.Observation, []string, error) {
	return readKilled(dir, sha, env, true)
}

func readKilled(dir, sha, env string, held bool) ([]g1.Observation, []string, error) {
	r, err := ReadRun(dir, sha, env)
	if err != nil {
		return nil, nil, err
	}
	read := func(name string, parse func([]byte) error) {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil {
			err = parse(b)
		}
		if err != nil {
			r.Unread[name] = g0a.MaskText(dir, err.Error())
		}
	}
	k := Kill{Held: held}
	if held {
		read(hitsFile, func(b []byte) error {
			k.Alive = slices.Contains(strings.Split(string(b), "\n"), fault.GateRollbackReplyHeld+" delay")
			return nil
		})
	} else {
		read(killFile, func(b []byte) error { return json.Unmarshal(b, &k) })
		read(killTimesFile, func(b []byte) error {
			var from, to float64
			_, err := fmt.Sscan(string(b), &from, &to)
			k.From, k.To = time.UnixMicro(int64(from*1e6)), time.UnixMicro(int64(to*1e6))
			if err == nil && (!strings.HasSuffix(string(b), "\n") || k.To.Before(k.From)) {
				err = errors.New("not two times in order and a newline")
			}
			return err
		})
	}
	var log string
	read(kamailioLog, func(b []byte) error {
		log = string(b)
		_, _, err := runjson.GuardLines(log)
		if err == nil {
			err = g1.LogCut(b)
		}
		return err
	})
	obs, notes := NG15Killed(r, k, log)
	return obs, notes, nil
}

// restoreLine is what g2.cfg logs of a rollback or restore that failed.
var restoreLine = regexp.MustCompile(`(?m)<script>: ((?:G2-RESTORE-|G2-PENDING-OFFER-FAILED|G4-ROLLBACK-REFUSED).*) ci=(\S+)$`)

// kamailioError is an error in Kamailio's log, with the process that wrote it.
var kamailioError = regexp.MustCompile(`(?m)^ *(\d+\(\d+\)) ERROR: (.*)$`)

// relayOff reports whether log has line, and before it as the last error of
// the same process that the set had no relay enabled to ask. Kamailio logs
// that too when a request got no reply, but then that request's error first.
// An error of g2.cfg ends what the process did before.
func relayOff(log, line string) bool {
	last, sent := map[string]string{}, map[string]bool{}
	for _, m := range kamailioError.FindAllStringSubmatch(log, -1) {
		if m[2] == line {
			return strings.HasSuffix(last[m[1]], "rtpp_function_call(): no available proxies") && !sent[m[1]]
		}
		last[m[1]] = m[2]
		sent[m[1]] = strings.Contains(m[2], "send_rtpp_command(): ") || sent[m[1]] && !strings.HasPrefix(m[2], "<script>: ")
	}
	return false
}

// NG15Killed judges a call whose relay's RTPengine or gate is killed after
// the offer of its re-INVITE and before ua-b refuses it. The relay ends with
// either, so the rollback gets no reply: Kamailio must send it with the
// call's claim and epoch, log its outcome as unknown and send no restore,
// ua-b's refusal must reach ua-a, and the relay's block must be quarantined.
// If the executor disabled the relay before the refusal, no rollback can go
// out, and the run does not show one. A run in which Kamailio went wrong
// whatever the kill did, or the killed relay's block is not quarantined, has
// no void precondition row, which would hide that. log is Kamailio's. A Held
// reply ends the relay after the rollback, and the rest is the same. If
// Kamailio sent no rollback, there is no reply to hold, and the run fails.
func NG15Killed(r Run, k Kill, log string) (obs []g1.Observation, notes []string) {
	const kase = "ng15"
	_, cs, c := r.setUp(m13Length)
	gate := netip.AddrPortFrom(c.Relay.IP, c.Relay.NGPort)
	reqs, err := requests(r.Bridge, r.Topology.Kamailio.IP, gate, c.ID)
	var wrong, fails, missing, voids []string
	if err != nil {
		voids = append(voids, "the bridge capture: "+err.Error())
	}
	if lost := r.bridgeLost(); lost != "" {
		voids = append(voids, lost)
	}
	if c.Relay.Name == "" {
		voids = append(voids, "the call's relay is not known: "+c.Lacks)
	}
	if len(cs) != 1 {
		voids = append(voids, fmt.Sprintf("%d re-INVITEs of ua-a are known, want 1", len(cs)))
		cs = []uint32{0}
	}
	prefix := requestPrefix(c.ID, cs[0])
	at := func(reqs []ngstream.Message, suffix string) []ngstream.Message {
		return slices.DeleteFunc(slices.Clone(reqs), func(q ngstream.Message) bool {
			id := ngString(q, "dra-request-id")
			return !strings.HasPrefix(id, prefix) || !strings.HasSuffix(id, suffix)
		})
	}
	queries, _ := requests(r.Bridge, r.Topology.Kamailio.IP, gate, rollbackCall+c.ID)
	offers, rollbacks := at(reqs, "-ro"), at(queries, "-rb")
	unknown := fmt.Sprintf("G2-RESTORE-UNKNOWN rc=-6 set=%d", c.Relay.SetID)

	fromUA := func(name string, is func(sipmsg.Message) bool) (sipMessage, bool) {
		ua, _ := r.Topology.UA(name)
		return firstSIP(r.Bridge, netip.AddrPortFrom(ua.IP, r.Topology.SIPPort), netip.AddrPortFrom(r.Topology.Kamailio.IP, r.Topology.SIPPort), c.ID,
			func(m sipmsg.Message) bool { return m.CSeqMethod == "INVITE" && m.CSeqNum == cs[0] && is(m) })
	}
	invite, invited := fromUA(r.A.Name, func(m sipmsg.Message) bool { return m.Method == "INVITE" })
	refusal, refused := fromUA(r.B.Name, func(m sipmsg.Message) bool { return m.Status >= 300 })

	// The kill is the driver's to place.
	killed := r.unread(k.files()...)
	recorded := len(killed) == 0
	if recorded {
		switch {
		case !k.Alive && k.Held:
			killed = append(killed, "the gate held no reply to a rollback")
		case !k.Alive:
			killed = append(killed, "the relay's "+k.Comm+" was gone before the kill")
		case c.Relay.Name == "":
			killed = append(killed, "the call's relay is not known, so neither is where the kill fell")
		case k.Held && len(rollbacks) > 0:
		case !k.Held && (len(offers) == 0 || !offers[0].At.Before(k.From) || len(rollbacks) > 0 && !k.To.Before(rollbacks[0].At)):
			killed = append(killed, "the kill did not fall between the re-INVITE's offer and its rollback")
		case len(rollbacks) == 0 && !refused && final(r.B.SIP, true, cs[0]).Status < 300:
			killed = append(killed, "ua-b refused no re-INVITE, so no rollback was due")
		case len(rollbacks) > 0:
			notes = append(notes, fmt.Sprintf("%s was killed %v before the rollback", k.Comm, rollbacks[0].At.Sub(k.To)))
		}
	}

	// What Kamailio did wrong whatever the kill did. The gate can hold only
	// the reply to a rollback that Kamailio sent.
	if len(voids) == 0 && len(offers) == 0 && invited && (k.Held || recorded && k.Alive && invite.At.Before(k.From)) {
		wrong = append(wrong, "Kamailio sent no offer for the re-INVITE")
	}
	if len(voids) == 0 && len(rollbacks) > 0 && refused && rollbacks[0].At.Before(refusal.At) {
		wrong = append(wrong, fmt.Sprintf("the rollback came %v before ua-b's refusal", refusal.At.Sub(rollbacks[0].At)))
	}
	switch {
	case len(rollbacks) == 0:
		missing = append(missing, "no query "+prefix+"...-rb")
		voids = append(voids, r.unread(kamailioLog)...)
		if relayOff(log, "<script>: "+unknown+" ci="+c.ID) {
			voids = append(voids, "the relay was disabled in Kamailio before the refusal")
		}
		if k.Held && refused && len(voids) == 0 {
			wrong, missing = append(wrong, missing...), nil
		}
	default:
		for _, key := range []string{"dra-claim-uid", "dra-relay-epoch"} {
			if got := ngString(rollbacks[0], key); got != c.Keys[key] {
				wrong = append(wrong, fmt.Sprintf("the rollback has %s %q, the call's offer %q", key, got, c.Keys[key]))
			}
		}
		if i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool {
			return u.Src == gate && slices.ContainsFunc(rollbacks, func(q ngstream.Message) bool { return strings.HasPrefix(string(u.Payload), q.Cookie+" ") })
		}); i >= 0 {
			fails = append(fails, fmt.Sprintf("the rollback got a reply after %v", r.Bridge[i].At.Sub(rollbacks[0].At)))
		}
	}
	if len(at(reqs, "-xo"))+len(at(reqs, "-xa")) > 0 {
		wrong = append(wrong, "Kamailio restored the call's last exchange")
	}
	if len(wrong) > 0 {
		voids = append(voids, killed...)
	}
	obs = append(obs, judged(kase+"-ng", slices.Concat(wrong, fails), missing, voids))

	fails, missing = nil, nil
	var lines []string
	for _, m := range restoreLine.FindAllStringSubmatch(log, -1) {
		if m[2] == c.ID {
			lines = append(lines, m[1])
		}
	}
	for _, l := range lines {
		if l != unknown {
			fails = append(fails, "Kamailio logged "+l)
		}
	}
	switch n := len(lines); {
	case n == 0:
		missing = append(missing, "Kamailio's log has no "+unknown+" of the call")
	case n > 1:
		fails = append(fails, fmt.Sprintf("Kamailio logged %d outcomes of one rollback", n))
	}
	obs = append(obs, judged(kase+"-unknown", fails, missing, r.unread(kamailioLog)))

	fails, missing = nil, nil
	for _, ua := range []struct {
		UA
		sent bool // it sent the refusal
	}{{r.A, false}, {r.B, true}} {
		switch got := final(ua.SIP, ua.sent, cs[0]).Status; {
		case got == 0:
			missing = append(missing, fmt.Sprintf("%s's sip.log has no final response to the re-INVITE", ua.Name))
		case got != 488:
			fails = append(fails, fmt.Sprintf("the re-INVITE ended with %d at %s, want 488", got, ua.Name))
		}
	}
	obs = append(obs, judged(kase+"-sip", fails, missing, slices.Concat(r.cut(r.A), r.cut(r.B))))

	fails, missing = nil, nil
	epoch := c.Keys["dra-relay-epoch"]
	if !slices.ContainsFunc(r.Quarantines, func(q v1alpha1.BlockQuarantine) bool { return slices.Contains(q.Spec.Epochs, epoch) }) {
		missing = append(missing, "no BlockQuarantine has the call's epoch "+epoch)
	}
	voids = r.unread("blockquarantines.json")
	if epoch == "" {
		voids = append(voids, "the epoch of the call's relay is not known")
	}
	// The quarantine is due wherever in the call the kill fell.
	if len(missing) > 0 && len(voids) == 0 && k.Alive && len(r.unread(k.files()[0])) == 0 {
		wrong = append(wrong, missing...)
		fails, missing, voids = missing, nil, killed
	}
	obs = append(obs, judged(kase+"-block", fails, missing, voids))
	if len(wrong) == 0 || len(killed) == 0 {
		obs = append(obs, g1.NewObservation(kase+"-precondition", nil, killed))
	}
	return obs, notes
}

// judged is the observation of kind for fails and missing, which only voids
// it beside voids.
func judged(kind string, fails, missing, voids []string) g1.Observation {
	if len(voids) > 0 {
		return g1.NewObservation(kind, fails, slices.Concat(voids, missing))
	}
	return g1.NewObservation(kind, append(fails, missing...), nil)
}
