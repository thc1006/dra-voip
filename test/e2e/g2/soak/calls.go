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

package soak

import (
	"bytes"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/pjlog"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

// placed is a call's call.json: its UAs, its length, whether it was placed
// when no fault was open, whether its callee was killed in it, the fault of
// its round and g2-path's exit status.
type placed struct {
	Caller  string `json:"caller"`
	Callee  string `json:"callee"`
	Seconds int    `json:"seconds"`
	Settled bool   `json:"settled"`
	Lost    bool   `json:"lost"`
	Fault   string `json:"fault"`
	Exit    int    `json:"exit"`
}

func (p placed) call() g0a.Call {
	return g0a.Call{Caller: p.Caller, Callee: p.Callee, Duration: time.Duration(p.Seconds) * time.Second}
}

// lateAnswer is how long after its callee's 200 a caller may get it. It
// sends no media before.
const lateAnswer = time.Second

// calls checks that each call that was answered was carried by one relay,
// connected in time and had its media from then until its caller hung up,
// that any other was refused, or got no answer from a Kamailio that was
// restarting, and that no call failed while no fault was open. Of a call
// that lost its callee it does not judge the media.
func calls(dir string, f *findings) {
	dirs, _ := filepath.Glob(filepath.Join(dir, "calls", "*"))
	b, err := os.ReadFile(filepath.Join(dir, "placed.txt"))
	if n, _ := strconv.Atoi(strings.TrimSpace(string(b))); n == 0 || n != len(dirs) {
		f.voidf("%d calls were placed, and %d have a directory: %v", n, len(dirs), err)
	}
	t, err := g2.CallTopology("soak", netip.MustParsePrefix("192.0.2.0/24"), netip.MustParseAddr("192.0.2.1"), 6)
	if err != nil {
		f.voidf("%v", err)
	}
	relays, whole := carriers(dir, f)
	for _, d := range dirs {
		var p placed
		name := filepath.Base(d)
		if err := g2.ReadJSON(d, "call.json", &p); err != nil {
			f.voidf("call %s: %v", name, err)
			continue
		}
		log, err := os.ReadFile(filepath.Join(d, p.Caller, "out", "pjsua.log"))
		if err != nil {
			f.voidf("call %s: %v", name, err)
			continue
		}
		callID, status, err := final(log)
		if err != nil || callID == "" {
			f.voidf("call %s: Call-ID %q in the caller's log: %v", name, callID, err)
			continue
		}
		switch {
		case status == 200:
			switch n := len(relays[callID]); {
			case n == 0 && !whole:
				f.voidf("call %s was answered, and no journal that was read shows its relay", name)
			case n != 1:
				f.failf("call %s, placed during %q, was answered, and %d relays carried it", name, p.Fault, n)
			}
			c := p.call()
			hungUp, err := g2.SentAt(log, time.Now(), "BYE")
			if err != nil {
				f.failf("call %s, placed during %q, was answered, and its caller did not hang up: %v", name, p.Fault, err)
				continue
			}
			if p.Exit != 0 {
				f.failf("call %s, placed during %q, was answered but did not end as it should", name, p.Fault)
			}
			if p.Lost {
				continue
			}
			connected, _ := g2.AnsweredAt(log, hungUp) // final found it
			callee, cerr := os.ReadFile(filepath.Join(d, p.Callee, "out", "pjsua.log"))
			if cerr == nil {
				switch answered, err := g2.AnsweredAt(callee, hungUp); {
				case err != nil:
					f.voidf("call %s: %s: %v", name, c.Callee, err)
				case connected.Sub(answered) > lateAnswer:
					f.failf("call %s, placed during %q, connected late: %s got the 200 %v after %s sent it", name, p.Fault, c.Caller, connected.Sub(answered), c.Callee)
				}
			}
			for _, ua := range [][2]string{{c.Caller, c.Callee}, {c.Callee, c.Caller}} {
				err := g2.HeardUntil(d, t, ua[0], ua[1], c.Duration, hungUp)
				steady := g2.SteadyBetween(d, t, ua[0], ua[1], connected, hungUp)
				switch {
				case errors.Is(err, g2.ErrNoRecording):
					f.voidf("call %s: %v", name, err)
				case err != nil && !errors.Is(err, g0a.ErrFaintOwnTone):
					f.failf("call %s, placed during %q, was answered but: %v", name, p.Fault, err)
				case steady != nil:
					f.failf("call %s, placed during %q, lost media: %v", name, p.Fault, steady)
				}
			}
			if cerr == nil {
				if _, err := g2.GotAt(callee, hungUp, "BYE"); err != nil {
					f.failf("call %s, placed during %q, was answered, and its callee did not learn of its end: %v", name, p.Fault, err)
				}
			}
		case p.Settled:
			f.failf("call %s got status %d while no fault was open", name, status)
		case status == 0 && p.Fault != "kamailio-restart":
			f.failf("call %s got no final answer during %q", name, p.Fault)
		}
	}
}

// carriers returns the epochs of the relays that carried each call, by
// Call-ID, and whether the watch and the journal of every relay in it were
// read whole.
func carriers(dir string, f *findings) (map[string][]string, bool) {
	out := map[string][]string{}
	epochs, err := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json"))
	whole := err == nil
	read := map[string]bool{}
	for _, re := range epochs {
		uid := re.Spec.ClaimUID
		if read[uid] {
			continue
		}
		read[uid] = true
		records, err := journal.Records(filepath.Join(dir, "relays", uid+".journal"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			f.voidf("the journal of claim %s: %v", uid, err)
		}
		whole = whole && err == nil
		epoch := re.Spec.Epoch
		// The seal has the journal's own epoch, if the claim has others too.
		if n := len(records); n > 0 && records[n-1].Kind == journal.Seal {
			epoch = records[n-1].ID
		}
		for id := range carried(records) {
			out[id] = append(out[id], epoch)
		}
	}
	return out, whole
}

// carried returns the calls, by Call-ID, whose first offer the relay of
// records accepted in time. After a refusal or an unknown outcome Kamailio
// tries the next set.
func carried(records []journal.Record) map[string]bool {
	first, out := map[string]string{}, map[string]bool{}
	for _, r := range records {
		if _, ok := first[r.CallID]; r.Kind == journal.Request && r.Result == "offer" && !ok {
			first[r.CallID] = r.ID
		}
		if r.CallID == "" || r.ID == "" || r.ID != first[r.CallID] {
			continue
		}
		switch {
		case r.Kind == journal.Unknown:
			first[r.CallID] = "" // a reply that comes now is late
		case r.Kind == journal.Reply && r.Result == "ok":
			out[r.CallID] = true
		}
	}
	return out
}

// final returns the Call-ID of the first INVITE that the pjsua log shows
// sent, and the final status that it got, 0 without one.
func final(log []byte) (callID string, status int, err error) {
	lines, err := pjlog.Parse(bytes.NewReader(log), time.Now())
	for _, l := range pjlog.SIPMessages(lines) {
		// pjsua logs the CRLF of a datagram as a newline.
		m, merr := sipmsg.Parse([]byte(strings.ReplaceAll(l.Text, "\n", "\r\n")))
		switch {
		case merr != nil:
		case l.Sent && m.IsRequest && m.Method == "INVITE" && callID == "":
			callID = m.CallID
		case !l.Sent && m.CallID == callID && m.CSeqMethod == "INVITE" && m.Status >= 200 && status == 0:
			status = m.Status
		}
	}
	return callID, status, err
}
