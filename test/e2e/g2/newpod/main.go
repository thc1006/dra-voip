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

// Command newpod judges a run of test/e2e/g2/newpod.sh and prints what
// the new Kamailio Pod did to the calls in progress.
//
// Usage: newpod DIR
//
// It fails when Kamailio did not open within 5 minutes, when Kamailio
// ended the answered call or that lost its audio before it hung up, when
// its BYE got no 200 or did not reach the callee, or when no new call was
// answered within a minute of the ControlTerm's Open, or one was before.
//
// What became of the ringing call, the relay's sessions and its block is
// printed only. A run without a failure is void when its Pod kept its
// dialogs, when evidence is missing, or when a UA paused or read its
// packets late.
package main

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

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// The Call-IDs that newpod.sh gives its two calls.
const (
	answered = "newpod-answered"
	ringing  = "newpod-ringing"
)

// relayBound is the most the relay may take for a packet after a pause of
// its sender: the time of one packet.
const relayBound = 20 * time.Millisecond

// openBound is the most Kamailio may take to open once the API server has
// its new Pod. newpod.sh waits longer.
const openBound = 5 * time.Minute

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: newpod DIR")
		os.Exit(2)
	}
	r := judge(os.Args[1])
	for _, l := range append(r.report, r.voids...) {
		fmt.Println(l)
	}
	fmt.Println("newpod: " + r.result())
	if r.result() != "PASS" {
		os.Exit(1)
	}
}

// run is a run of newpod.sh: its directory, the marks of its times.txt,
// what to print of it, why it fails and what could not be judged.
type run struct {
	dir                  string
	at                   map[string]time.Time
	report, fails, voids []string
}

func (r *run) say(format string, a ...any) { r.report = append(r.report, fmt.Sprintf(format, a...)) }

func (r *run) fail(format string, a ...any) { r.fails = append(r.fails, fmt.Sprintf(format, a...)) }

func (r *run) void(format string, a ...any) {
	if why := "void: " + fmt.Sprintf(format, a...); !slices.Contains(r.voids, why) {
		r.voids = append(r.voids, why)
	}
}

func (r *run) result() string {
	switch {
	case len(r.fails) > 0:
		return "FAIL\n" + strings.Join(r.fails, "\n")
	case len(r.voids) > 0:
		return "void"
	}
	return "PASS"
}

// judge judges the run in dir.
func judge(dir string) *run {
	r := &run{dir: dir}
	r.times()
	r.notes()
	r.dialogs()
	r.opened()
	r.hungUp()
	r.newCalls()
	r.ringingCall()
	r.relay()
	return r
}

// times reads times.txt, whose last mark of each name counts.
func (r *run) times() {
	r.at = map[string]time.Time{}
	b, err := os.ReadFile(filepath.Join(r.dir, "times.txt"))
	if err != nil {
		r.void("%v", err)
	}
	for l := range strings.Lines(string(b)) {
		name, ns, _ := strings.Cut(l, " ")
		n, err := strconv.ParseInt(strings.TrimSuffix(ns, "\n"), 10, 64)
		if err != nil || !strings.HasSuffix(ns, "\n") {
			r.void("times.txt has a line %q", l)
			continue
		}
		r.at[name] = time.Unix(0, n).UTC()
	}
}

// notes says what was replaced, and what newpod.sh noted of the run.
func (r *run) notes() {
	pods, err := os.ReadFile(filepath.Join(r.dir, "pods.txt"))
	if err != nil || !strings.HasSuffix(string(pods), "\n") {
		r.void("pods.txt does not name the Pods: %v", err)
	}
	notes, err := os.ReadFile(filepath.Join(r.dir, "notes.txt"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.void("%v", err)
	}
	for l := range strings.Lines(string(pods) + string(notes)) {
		r.say("%s", strings.TrimSpace(l))
	}
}

// justBefore reports whether t is in the 5 minutes before the replacement.
func (r *run) justBefore(t time.Time) bool {
	return t.Before(r.at["replace"]) && t.After(r.at["replace"].Add(-5*time.Minute))
}

// has reports whether times.txt has every mark, and voids r if not.
func (r *run) has(marks ...string) bool {
	ok := true
	for _, m := range marks {
		if r.at[m].IsZero() {
			r.void("times.txt has no %s", m)
			ok = false
		}
	}
	return ok
}

// dialogs voids a run that did not have the answered call's dialog, or
// whose new Pod kept it. Kamailio writes a dialog to its database once the
// call is answered.
func (r *run) dialogs() {
	for _, c := range [][2]string{{"dialogs-before.txt", answered}, {"dialogs-after.txt", ""}} {
		b, err := os.ReadFile(filepath.Join(r.dir, c[0]))
		if err != nil {
			r.void("%v", err)
			continue
		}
		ids := slices.DeleteFunc(strings.Fields(string(b)), func(id string) bool { return id != answered && id != ringing })
		if got := strings.Join(ids, " "); got != c[1] {
			r.void("%s: dialogs %q of the two calls, want %q", c[0], got, c[1])
		}
	}
}

// opened judges when the ControlTerm said Open. closed is when newpod.sh
// began its last look that did not find that.
func (r *run) opened() {
	if !r.at["replaced"].IsZero() && r.at["closed"].Sub(r.at["replaced"]) > openBound {
		r.fail("the ControlTerm did not say Open within %v of the new Pod", openBound)
		return
	}
	if r.has("gone", "closed", "open") {
		r.say("the ControlTerm said Open %v after the old Pod was gone", r.at["open"].Sub(r.at["gone"]).Round(time.Millisecond))
	}
}

// sipLog returns the lines of the sip.log of ua in dir that can be read,
// and whether these are all.
func (r *run) sipLog(dir, ua string) ([]sip.SIPLine, bool) {
	path := filepath.Join(dir, ua, "out/sip.log")
	lines, err := sip.ReadSIPLog(filepath.Join(r.dir, path))
	if err == nil && len(lines) == 0 {
		err = fmt.Errorf("%s is empty", path)
	}
	if err != nil {
		r.void("%v", err)
	}
	return lines, err == nil
}

// find returns the first of lines that a UA sent or got with status, 0 for
// a request, of method.
func find(lines []sip.SIPLine, sent bool, status int, method string) (sip.SIPLine, bool) {
	i := slices.IndexFunc(lines, func(l sip.SIPLine) bool { return l.Sent == sent && l.Status == status && l.Method == method })
	if i < 0 {
		return sip.SIPLine{}, false
	}
	return lines[i], true
}

// hungUp judges that ua-a ended the answered call after Open, and not
// Kamailio, and the audio up to that.
func (r *run) hungUp() {
	a, wholeA := r.sipLog("answered", "ua-a")
	b, wholeB := r.sipLog("answered", "ua-b")
	bye, sent := find(a, true, 0, "BYE")
	if l, ok := find(a, false, 0, "BYE"); ok {
		r.fail("ua-a got a BYE at %s", l.At.Format(time.TimeOnly))
	}
	got, reached := find(b, false, 0, "BYE")
	if reached && (sent && got.At.Before(bye.At) || !sent && wholeA) {
		r.fail("ua-b got a BYE at %s that ua-a had not sent", got.At.Format(time.TimeOnly))
	}
	if !sent {
		r.void("ua-a sent no BYE")
		return
	}
	r.say("ua-a hung up at %s", bye.At.Format(time.TimeOnly))
	if !reached && wholeB {
		r.fail("ua-b got no BYE")
	}
	if _, ok := find(a, false, 200, "BYE"); !ok && wholeA {
		r.fail("ua-a got no 200 to its BYE")
	}
	if !r.has("replace", "open") {
		return
	}
	if bye.At.Before(r.at["open"]) {
		r.void("ua-a hung up before Open")
	}
	r.audio(bye.At)
}

// audio judges that both UAs heard each other from the start of the
// replacement to the BYE. A gap that is not the relay's voids the run.
// CheckTone hears only the middle second of a recording.
func (r *run) audio(bye time.Time) {
	var t topology.Topology
	text, err := os.ReadFile(filepath.Join(r.dir, "answered/topology.json"))
	if err := errors.Join(err, json.Unmarshal(text, &t)); err != nil {
		r.void("answered/topology.json: %v", err)
		return
	}
	bridge, lost := bridgeCapture(r.dir)
	for _, p := range [][2]string{{"ua-a", "ua-b"}, {"ua-b", "ua-a"}} {
		out := func(ua, f string) string { return filepath.Join(r.dir, "answered", ua, "out", f) }
		own, oerr := t.UA(p[0])
		peer, perr := t.UA(p[1])
		if err := errors.Join(oerr, perr); err != nil {
			r.void("%v", err)
			continue
		}
		if _, s, err := wav.Read(out(p[0], "recv.wav")); err != nil {
			r.void("%v", err)
		} else if err := g0a.CheckTone(s, tone.Frequencies[peer.Tone], tone.Frequencies[own.Tone], g0a.ToneAmplitude); err != nil {
			r.fail("%s does not hear %s: %v", p[0], p[1], err)
		}
		in, ierr := sip.ReadPackets(out(p[0], "rtp-in.tsv"))
		sent, serr := sip.ReadPackets(out(p[1], "rtp-out.tsv"))
		if err := errors.Join(ierr, serr); err != nil || len(in) == 0 || len(sent) == 0 {
			r.void("%s sent %d packets and %s got %d, of those that can be read: %v", p[1], len(sent), p[0], len(in), err)
			continue
		}
		way := sip.Way{
			Sender: p[1], SIP: netip.AddrPortFrom(peer.IP, t.SIPPort), Peer: p[0], PeerSIP: netip.AddrPortFrom(own.IP, t.SIPPort),
			Call: answered, Up: sent[0].To, Down: netip.AddrPortFrom(own.IP, own.RTPPort), Bridge: bridge, Lost: lost, Bound: relayBound,
		}
		gaps, pauses := way.Gaps(in, r.at["replace"], bye, bye)
		for _, why := range gaps {
			r.fail("%s does not hear %s: %s", p[0], p[1], why)
		}
		for _, why := range pauses {
			r.void("%s from %s: %s", p[0], p[1], why)
		}
	}
}

// bridgeCapture reads dir's capture of the bridge, and why it may have
// lost a packet.
func bridgeCapture(dir string) ([]capture.UDP, string) {
	udps, st, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	stderr, serr := os.ReadFile(filepath.Join(dir, "capture/bridge.stderr"))
	if err := errors.Join(err, serr); err != nil {
		return nil, err.Error()
	}
	return udps, sip.BridgeLost(st, string(stderr))
}

// newCalls judges when the first new call after the old Pod was answered.
func (r *run) newCalls() {
	logs, err := filepath.Glob(filepath.Join(r.dir, "new-*"))
	if err != nil {
		r.void("%v", err)
	}
	var first, last time.Time // the first answer, the last INVITE
	whole := true
	for _, log := range logs {
		lines, ok := r.sipLog(filepath.Base(log), "ua-e")
		whole = whole && ok
		if l, ok := find(lines, true, 0, "INVITE"); ok && l.At.After(last) {
			last = l.At
		}
		if l, ok := find(lines, false, 200, "INVITE"); ok && l.At.After(r.at["gone"]) && (first.IsZero() || l.At.Before(first)) {
			first = l.At
		}
	}
	if !r.has("gone", "closed") {
		return
	}
	// The executor opens Kamailio just before the ControlTerm says so.
	if !first.IsZero() && first.Before(r.at["closed"].Add(-time.Second)) {
		r.fail("a new call was answered before Open")
	}
	if !r.has("open") {
		return
	}
	bound := r.at["open"].Add(time.Minute)
	switch late := first.IsZero() || first.After(bound); {
	case late && (!whole || first.IsZero() && last.Before(bound)):
		r.void("no answer to a new call within a minute of Open, but not every try is known")
	case late:
		r.fail("no new call was answered within a minute of Open")
	}
	if !first.IsZero() {
		r.say("first new call answered %v after the old Pod was gone, of %d calls tried", first.Sub(r.at["gone"]).Round(time.Millisecond), len(logs))
	}
}

// ringingCall says what the UAs of the ringing call sent and got after
// Open. It must have rung before the replacement, and ua-d must have sent a
// final answer or got a CANCEL.
func (r *run) ringingCall() {
	c, _ := r.sipLog("ringing", "ua-c")
	d, _ := r.sipLog("ringing", "ua-d")
	if !r.has("replace", "open") {
		return
	}
	rang, okC := find(c, false, 180, "INVITE")
	sent, okD := find(d, true, 180, "INVITE")
	if !okC || !okD || !r.justBefore(rang.At) || !r.justBefore(sent.At) {
		r.void("the call of ua-c did not ring at ua-d just before the replacement")
	}
	if !slices.ContainsFunc(d, func(l sip.SIPLine) bool {
		return l.Sent && l.Status >= 200 && l.Method == "INVITE" || !l.Sent && l.Status == 0 && l.Method == "CANCEL"
	}) {
		r.void("ua-d neither answered the ringing call nor got a CANCEL")
	}
	for i, lines := range [][]sip.SIPLine{c, d} {
		for _, l := range lines {
			if l.At.After(r.at["open"]) {
				r.say("ringing call, %s after Open: %s sent %t %s (%s)", []string{"ua-c", "ua-d"}[i], l.At.Format(time.TimeOnly), l.Sent, l.Start, l.Method)
			}
		}
	}
}

// relay says what relay-1 got of each call, when RTPengine logged it after
// Open, and what the drain did.
func (r *run) relay() {
	var re v1alpha1.RelayEpoch
	b, err := os.ReadFile(filepath.Join(r.dir, "relayepoch.json"))
	if err := errors.Join(err, json.Unmarshal(b, &re)); err != nil {
		r.void("relayepoch.json: %v", err)
	}
	if re.Status.Node.Phase == "" {
		r.void("relayepoch.json has no phase")
	} else if r.has("drain", "drained") {
		r.say("%v after the drain the relay's epoch is %s", r.at["drained"].Sub(r.at["drain"]).Round(time.Second), re.Status.Node.Phase)
	}
	records, err := journal.Records(filepath.Join(r.dir, "ng-"+re.Spec.ClaimUID+".journal"))
	if err != nil {
		r.void("%v", err)
	}
	log, err := os.ReadFile(filepath.Join(r.dir, "summary/relay-relay-1.log"))
	if err := errors.Join(err, g1.LogCut(log)); err != nil {
		r.void("summary/relay-relay-1.log: %v", err)
	}
	if !r.has("replace", "open") {
		return
	}
	for _, id := range []string{answered, ringing} {
		var ids []string
		for _, rec := range records {
			if rec.CallID == id && rec.Kind == journal.Request {
				ids = append(ids, rec.ID)
			}
		}
		r.say("%s: the relay's requests %q", id, ids)
		placed := false // RTPengine logged the call before the replacement
		for l := range strings.Lines(string(log)) {
			stamp, _, _ := strings.Cut(strings.TrimPrefix(l, "["), "]")
			s, err := strconv.ParseFloat(stamp, 64)
			if err != nil || !strings.Contains(l, id) {
				continue
			}
			t := time.UnixMicro(int64(s * 1e6))
			placed = placed || r.justBefore(t)
			if t.After(r.at["open"]) {
				r.say("%s: %.1f s after Open: %s", id, t.Sub(r.at["open"]).Seconds(), strings.TrimSpace(l))
			}
		}
		if len(ids) == 0 || !placed {
			r.void("%s: %d requests in the relay's journal; in its log before the replacement: %t", id, len(ids), placed)
		}
	}
}
