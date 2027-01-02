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
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// refreshFor is how long M15-P2's call lasts at least.
const refreshFor = 10 * time.Minute

// sessionInterval is the session interval of M15-P2's UAs (g0a.TimerArgs).
const sessionInterval = 90 * time.Second

// refresh is the kind of M15-P2's observation.
const refresh = "m15-session-refresh"

// Refreshed judges, as Path does but for heard, a run of the path case whose
// UAs refresh the session, whether each UA hears the other throughout the
// call, and sessionRefresh on its bridge capture.
func Refreshed(dir string) (fail, void error) {
	call := filepath.Join(dir, "call")
	// Blocked is Path but for heard.
	fail, void = Blocked(dir)
	if c, err := g0a.ReadCall(call); err != nil {
		void = errors.Join(void, err)
	} else {
		// Throughout takes only the UAs' tones from the topology.
		heard, own := Throughout(call, topology.G0a(), c)
		for _, o := range []g1.Observation{heard, own} {
			broken, unread := failOrVoid(o)
			fail, void = errors.Join(fail, broken), errors.Join(void, unread)
		}
	}
	f, err := os.Open(filepath.Join(call, "run.json"))
	if err != nil {
		return fail, errors.Join(void, err)
	}
	r, err := runjson.Decode(f)
	if err = errors.Join(err, f.Close()); err != nil {
		return fail, errors.Join(void, err)
	}
	moved, unseen := failOrVoid(callRefresh(call, r))
	return errors.Join(fail, moved), errors.Join(void, unseen)
}

// RefreshedJudgments are Judgments of r, the formal run of M15-P2 in call,
// with those of callRefresh and Throughout.
func RefreshedJudgments(dir, call string, r runjson.Run) ([]runjson.Judgment, []runjson.File, error) {
	js, files, err := Judgments(dir, call, r.Start, r.End)
	c, cerr := g0a.ReadCall(call)
	if err := cmp.Or(err, cerr); err != nil {
		return nil, nil, err
	}
	gaps, heard, own := throughout(call, topology.G0a(), c)
	caller, callee := runjson.ID(c.Caller+"-wav"), runjson.ID(c.Callee+"-wav")
	return append(js, Observed(callRefresh(call, r), "packets", r, "bridge-pcap"),
		atGap(Observed(heard, "pass", r, caller, callee), gaps, call, r), Observed(own, "own-frequency", r, caller, callee)), files, nil
}

// lead is how long before a gap its cause may be: netem holds a packet for
// up to 220 ms and the jitter buffer for up to 500 ms.
const lead = time.Second

// atGap is j, which fails if there are gaps, with the span of the start of a
// gap, one that no maintenance window of r overlaps if there is one. A window
// more than a second into a gap did not cause it. A gap that pjsua.log gives
// no time cannot be laid to maintenance: j is of kind path.
func atGap(j runjson.Judgment, gaps map[string][]gap, call string, r runjson.Run) runjson.Judgment {
	for _, ua := range slices.Sorted(maps.Keys(gaps)) {
		if len(gaps[ua]) == 0 {
			continue
		}
		w0, _, err := playback(filepath.Join(call, ua, "out"), r.Start)
		if err != nil {
			j.Kind, j.MaintenanceSensitive = "path", false
			j.Reasons = append(j.Reasons, reason("observation-requirement/m15-heard-throughout", errors.New(g0a.MaskText(call, err.Error()))))
			return j
		}
		for _, g := range gaps[ua] {
			from, to := w0.Add(g.from-lead), w0.Add(min(g.to, g.from+time.Second))
			j.EvidenceFrom, j.EvidenceTo = &from, &to
			r.Judgments = []runjson.Judgment{j}
			if runjson.SetWindows(&r); len(r.Judgments[0].MaintenanceWindows) == 0 {
				return j
			}
		}
	}
	return j
}

// failOrVoid is o as an error of its result, unless it holds.
func failOrVoid(o g1.Observation) (fail, void error) {
	why := fmt.Errorf("%s %s: %q", o.Kind, o.Result, o.Reasons)
	switch o.Result {
	case "holds":
		return nil, nil
	case "fail":
		return why, nil
	}
	return nil, why
}

// callRefresh judges sessionRefresh from the bridge capture of r in call.
func callRefresh(call string, r runjson.Run) g1.Observation {
	hops, st, voids, err := bridgeHops(call, r, hopsOf)
	if err != nil {
		return g1.NewObservation(refresh, nil, []string{err.Error()})
	}
	return sessionRefresh(hops, st, voids)
}

// sessionRefresh judges M15-P2's m15-session-refresh on the hops of a call,
// the caller's first, read with st. Each INVITE and UPDATE of a UA reaches
// the other UA and gets a 2xx, both with the session timers as they were
// sent; Kamailio's SDP to a UA keeps the relay's address and port; and a UA
// ends the call, not Kamailio. It is void for voids, when the capture may
// have missed a message, and when a 2xx has another interval than
// sessionInterval, the UAs did not refresh by UPDATE within each one, or a
// UA ended the call before refreshFor.
func sessionRefresh(hops [2]sipHop, st capture.Stats, voids []string) g1.Observation {
	voids = append(voids, lost(st)...)
	var fails []string
	// What is not in the capture is a failure only if the capture is whole.
	whole := len(voids) == 0
	absent := func(format string, args ...any) {
		if whole {
			fails = append(fails, fmt.Sprintf(format, args...))
		}
	}
	void := func(format string, args ...any) { voids = append(voids, fmt.Sprintf(format, args...)) }

	var sent []txn
	txns := [2][]txn{transactions(hops[0]), transactions(hops[1])}
	var bye txn
	for i, h := range hops {
		fails = append(fails, relayMoved(h)...)
		for _, t := range txns[i] {
			switch {
			case t.method() == "BYE" && (bye.at.IsZero() || t.at.Before(bye.at)):
				bye = t
			case t.method() != "BYE" && t.fromUA:
				sent = append(sent, t)
			}
		}
	}
	slices.SortStableFunc(sent, func(a, b txn) int { return a.at.Compare(b.at) })

	var first, last time.Time
	for _, t := range sent {
		p := relayed(t, hops, txns)
		switch code := t.code(); {
		case p.code() != "" && p.code()[0] != '2':
			fails = append(fails, fmt.Sprintf("the other UA answered %s with %q", t, p.resp.Start))
			continue
		case code == "":
			absent("%s got no final response", t)
			continue
		case code[0] != '2':
			fails = append(fails, fmt.Sprintf("%s got %q", t, t.resp.Start))
			continue
		case p.code() == "":
			absent("%s got %q, but the other UA did not answer it", t, t.resp.Start)
			continue
		}
		for _, m := range [][2]sipua.Msg{{t.req, p.req}, {p.resp, t.resp}} {
			if in, out := timers(m[0]), timers(m[1]); !slices.Equal(in, out) {
				fails = append(fails, fmt.Sprintf("Kamailio got %q of %s with %v and sent it with %v", m[0].Start, t, in, out))
			}
		}
		if got := expires(t.resp); got != sessionInterval {
			void("the 2xx to %s has a session interval of %v, not %v", t, got, sessionInterval)
		}
		if first.IsZero() {
			first, last = t.answered, t.answered
			continue
		}
		if t.method() != "UPDATE" {
			void("%s is not a refresh by UPDATE", t)
		}
		if gap := t.answered.Sub(last); gap > sessionInterval {
			void("%s came %v after the refresh before it, over the interval of %v", t, gap, sessionInterval)
		}
		last = t.answered
	}
	switch {
	case first.IsZero():
		void("no INVITE got a 2xx")
	case bye.at.IsZero():
		void("the capture has no BYE")
	case !bye.fromUA:
		absent("Kamailio ended the call %v after its 2xx", bye.at.Sub(first))
	case bye.at.Sub(first) < refreshFor:
		void("%s ended the call after %v, under %v: %q", bye.ua, bye.at.Sub(first), refreshFor, bye.req.All("reason"))
	case bye.at.Sub(last) > sessionInterval:
		void("no refresh in the last %v of the call, over the interval of %v", bye.at.Sub(last), sessionInterval)
	}
	return g1.NewObservation(refresh, fails, voids)
}

// txn is an INVITE, UPDATE or BYE on a hop with its final response, if any.
type txn struct {
	ua           netip.AddrPort // the hop's
	fromUA       bool           // not from Kamailio
	req, resp    sipua.Msg
	at, answered time.Time
}

func (t txn) String() string {
	return fmt.Sprintf("%s (CSeq %s) from %s at %s", t.method(), t.req.Get("cseq"), t.ua, t.at.UTC().Format(time.TimeOnly))
}

func (t txn) method() string {
	m, _, _ := strings.Cut(t.req.Start, " ")
	return m
}

// code is the status code of t's final response, or "".
func (t txn) code() string {
	if f := strings.Fields(t.resp.Start); len(f) > 1 {
		return f[1]
	}
	return ""
}

// transactions returns the INVITEs, UPDATEs and BYEs of h, each once, with
// the first final response to each.
func transactions(h sipHop) []txn {
	var out []txn
	for i, m := range h.msgs {
		fromUA, isResp := h.from[i] == h.ua, strings.HasPrefix(m.Start, "SIP/2.0 ")
		j := slices.IndexFunc(out, func(t txn) bool { return t.req.Get("cseq") == m.Get("cseq") && t.fromUA == (fromUA != isResp) })
		t := txn{ua: h.ua, fromUA: fromUA, req: m, at: h.at[i]}
		switch {
		case !isResp && j < 0 && slices.Contains([]string{"INVITE", "UPDATE", "BYE"}, t.method()):
			out = append(out, t)
		case isResp && j >= 0 && out[j].code() == "" && !strings.HasPrefix(m.Start, "SIP/2.0 1"):
			out[j].resp, out[j].answered = m, h.at[i]
		}
	}
	return out
}

// relayed returns t, a UA's, as Kamailio sent it to the other UA, or none.
func relayed(t txn, hops [2]sipHop, txns [2][]txn) txn {
	other := txns[0]
	if t.ua == hops[0].ua {
		other = txns[1]
	}
	i := slices.IndexFunc(other, func(p txn) bool { return !p.fromUA && p.req.Get("cseq") == t.req.Get("cseq") })
	if i < 0 {
		return txn{}
	}
	return other[i]
}

// expires is the session interval in m, a 2xx, or 0.
func expires(m sipua.Msg) time.Duration {
	v, _, _ := strings.Cut(m.Get("session-expires"), ";")
	n, _ := strconv.Atoi(strings.TrimSpace(v))
	return time.Duration(n) * time.Second
}

// relayMoved returns each SDP from Kamailio on h that gives the UA another
// address or port than the first one did. The formats may differ: a refresh
// by re-INVITE may offer only those of the last answer.
func relayMoved(h sipHop) []string {
	var first string
	var why []string
	for i, m := range h.msgs {
		if h.from[i] == h.ua || m.Body == "" {
			continue
		}
		var media []string
		for l := range strings.Lines(m.Body) {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "c=") {
				media = append(media, l)
			} else if f := strings.Fields(l); strings.HasPrefix(l, "m=") {
				media = append(media, strings.Join(f[:min(3, len(f))], " "))
			}
		}
		switch got := strings.Join(media, ", "); {
		case first == "":
			first = got
		case got != first:
			why = append(why, fmt.Sprintf("Kamailio's SDP in %q (CSeq %s) to %s has %q, not %q as at first", m.Start, m.Get("cseq"), h.ua, got, first))
		}
	}
	return why
}
