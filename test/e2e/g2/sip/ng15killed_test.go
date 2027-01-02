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
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/capture"
)

// ng15KilledRun returns M19's run up to its second re-INVITE, with no NG
// reply once the relay is killed, 5 ms after the offer of the first one.
func ng15KilledRun(t *testing.T) (r Run, k Kill, log, id string) {
	t.Helper()
	r, queries, _ := m19Run(t)
	id = queries[0].CallID
	_, offer := r.offers()
	k = Kill{Comm: "rtpengine", Alive: true, From: offer.Add(5 * time.Millisecond), To: offer.Add(6 * time.Millisecond)}
	drop(&r, func(u capture.UDP) bool {
		return bytes.Contains(u.Payload, []byte("CSeq: 3 INVITE")) || bytes.Contains(u.Payload, []byte("-3-c-")) ||
			u.At.After(k.To) && u.Src.String() == queries[0].Relay
	})
	for i, u := range r.Bridge {
		if bytes.Contains(u.Payload, []byte(rollbackCall)) {
			r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("14:dra-request-id"), []byte("15:dra-relay-epoch4:ep-114:dra-request-id"), 1)
		}
	}
	invite := sipDatagram(0, uaASIP, kamSIP, "INVITE sip:ua-b@10.77.0.10:5060 SIP/2.0", "2 INVITE", "")
	invite.At, invite.Payload = offer.Add(-time.Millisecond), bytes.Replace(invite.Payload, []byte("m13"), []byte(id), 1)
	r.Bridge = append(r.Bridge, invite)
	slices.SortStableFunc(r.Bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	for _, ua := range []*UA{&r.A, &r.B} {
		ua.SIP = slices.DeleteFunc(slices.Clone(ua.SIP), func(l SIPLine) bool { return l.CSeq == 3 && l.Method != "BYE" })
	}
	r.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Epochs: []string{"ep-1"}}}}
	_, _, c := r.setUp(m13Length)
	log = "0(1) INFO: <script>: G2-READY\n" + unknownLine(c.Relay.SetID, id)
	return r, k, log, id
}

func unknownLine(set int, id string) string {
	return fmt.Sprintf(" 7(12) ERROR: <script>: G2-RESTORE-UNKNOWN rc=-6 set=%d ci=%s\n", set, id)
}

// answerAfterRollback has the relay's gate send payload 1 ms after the
// rollback, whose cookie is q0.
func answerAfterRollback(r *Run, payload string) {
	i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	q := r.Bridge[i]
	r.Bridge = slices.Insert(slices.Clone(r.Bridge), i+1, capture.UDP{At: q.At.Add(time.Millisecond), Src: q.Dst, Dst: q.Src, Payload: []byte(payload)})
}

// refused500 gives ua-a a 500 in place of ua-b's 488.
func refused500(r *Run, _ *Kill) {
	r.A.SIP = slices.Clone(r.A.SIP)
	for i, l := range r.A.SIP {
		if l.Status == 488 {
			r.A.SIP[i].Status = 500
		}
	}
}

// Kamailio's line before its unknown one, of the same process or another.
const (
	noneLeft     = " 7(12) ERROR: rtpengine [rtpengine.c:4751]: select_rtpp_node(): rtpengine failed to select new for calllen=4\n"
	noProxies    = " 7(12) ERROR: rtpengine [rtpengine.c:3872]: rtpp_function_call(): no available proxies\n"
	noReply      = " 7(12) ERROR: rtpengine [rtpengine.c:4485]: send_rtpp_command(): timeout waiting reply for command \"query\" from RTPEngine <udp:10.77.0.11:16450>\n"
	otherProxies = " 8(13) ERROR: rtpengine [rtpengine.c:3872]: rtpp_function_call(): no available proxies\n"
)

func TestNG15Killed(t *testing.T) {
	t.Parallel()
	good, kill, log, id := ng15KilledRun(t)
	_, _, c := good.setUp(m13Length)
	noRollback := func(edit func(*Run, *string)) func(*Run, *Kill, *string) {
		return func(r *Run, _ *Kill, log *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
			edit(r, log)
		}
	}
	noLogB := func(r *Run, _ *string) {
		r.B.SIP, r.Unread = nil, map[string]string{"ua-b/out/sip.log": "missing"}
	}
	for _, tc := range []struct {
		name string
		edit func(*Run, *Kill, *string)
		want string // ng, unknown, sip, block and precondition
	}{
		{"no reply", func(*Run, *Kill, *string) {}, "holds holds holds holds holds"},
		{"no rollback", noRollback(func(*Run, *string) {}), "fail holds holds holds holds"},
		{"no rollback in a cut capture", noRollback(func(r *Run, _ *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("SIP/2.0 488")) })
			r.BridgeStderr = ""
		}), "void holds holds holds holds"},
		{"another INVITE refused", noRollback(func(r *Run, _ *string) {
			for i, u := range r.Bridge {
				if bytes.HasPrefix(u.Payload, []byte("SIP/2.0 488")) {
					r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("CSeq: 2 INVITE"), []byte("CSeq: 1 INVITE"), 1)
				}
			}
			r.B.SIP = slices.DeleteFunc(slices.Clone(r.B.SIP), func(l SIPLine) bool { return l.Status == 488 })
		}), "fail holds fail holds void"},
		{"re-INVITE accepted", noRollback(func(r *Run, _ *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("SIP/2.0 488")) })
			r.B.SIP = slices.Clone(r.B.SIP)
			for i, l := range r.B.SIP {
				if l.Status == 488 {
					r.B.SIP[i].Status = 200
				}
			}
		}), "fail holds fail holds void"},
		{"no rollback and no sip.log of ua-b", noRollback(noLogB), "fail holds void holds holds"},
		{"no rollback due and no sip.log of ua-b", noRollback(func(r *Run, log *string) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("SIP/2.0 488")) })
			noLogB(r, log)
		}), "fail holds void holds void"},
		{"the relay disabled", noRollback(func(_ *Run, log *string) { *log = noneLeft + noProxies + *log }), "void holds holds holds holds"},
		{"no relay after a query with no reply", noRollback(func(_ *Run, log *string) { *log = noReply + noneLeft + noProxies + *log }), "fail holds holds holds holds"},
		{"no reply in an earlier call", noRollback(func(_ *Run, log *string) {
			*log = noReply + noneLeft + noProxies + unknownLine(c.Relay.SetID, "other") + noneLeft + noProxies + *log
		}), "void holds holds holds holds"},
		{"no reply in another process", noRollback(func(_ *Run, log *string) {
			*log = strings.Replace(noReply, "7(12)", "8(13)", 1) + noneLeft + noProxies + *log
		}), "void holds holds holds holds"},
		{"no relay in another process", noRollback(func(_ *Run, log *string) { *log = otherProxies + *log }), "fail holds holds holds holds"},
		{"no relay earlier", noRollback(func(_ *Run, log *string) {
			*log = noProxies + " 7(12) ERROR: <script>: other\n" + *log
		}), "fail holds holds holds holds"},
		{"no relay after", noRollback(func(_ *Run, log *string) { *log += noProxies }), "fail holds holds holds holds"},
		{"no rollback and a cut log", noRollback(func(r *Run, _ *string) {
			r.Unread = map[string]string{kamailioLog: "cut"}
		}), "void void holds holds holds"},
		{"another epoch and the relay disabled", func(r *Run, _ *Kill, log *string) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte(rollbackCall)) {
					r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("4:ep-1"), []byte("4:ep-2"), 1)
				}
			}
			*log = noProxies + *log
		}, "fail holds holds holds holds"},
		{"another epoch", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte(rollbackCall)) {
					r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("4:ep-1"), []byte("4:ep-2"), 1)
				}
			}
		}, "fail holds holds holds holds"},
		{"another claim", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("15:dra-relay-epoch4:ep-114:dra-request-id"), []byte("13:dra-claim-uid7:claim-215:dra-relay-epoch4:ep-114:dra-request-id"), 1)
			}
		}, "fail holds holds holds holds"},
		{"a reply to the rollback", func(r *Run, _ *Kill, _ *string) { answerAfterRollback(r, "q0 d6:result2:oke") }, "fail holds holds holds holds"},
		{"a reply to the rollback in a cut capture", func(r *Run, _ *Kill, _ *string) {
			answerAfterRollback(r, "q0 d6:result2:oke")
			r.BridgeStderr = ""
		}, "fail holds holds holds holds"},
		{"a reply to a ping", func(r *Run, _ *Kill, _ *string) { answerAfterRollback(r, "p0 d6:result4:ponge") }, "holds holds holds holds holds"},
		{"a restore", func(r *Run, _ *Kill, _ *string) {
			for i, u := range r.Bridge {
				if bytes.Contains(u.Payload, []byte("-2-c-ro")) {
					u.Payload = append([]byte("x"), bytes.Replace(u.Payload, []byte("-2-c-ro"), []byte("-2-c-xo"), 1)...)
					r.Bridge = slices.Insert(r.Bridge, i+1, u)
					return
				}
			}
		}, "fail holds holds holds holds"},
		{"no line", func(_ *Run, _ *Kill, log *string) { *log = "<script>: G2-READY\n" }, "holds fail holds holds holds"},
		{"a refusal", func(_ *Run, _ *Kill, log *string) {
			*log = "<script>: G4-ROLLBACK-REFUSED set=1 ci=" + id + "\n" + *log
		}, "holds fail holds holds holds"},
		{"two lines", func(_ *Run, _ *Kill, log *string) { *log += unknownLine(c.Relay.SetID, id) }, "holds fail holds holds holds"},
		{"another call's line", func(_ *Run, _ *Kill, log *string) { *log += unknownLine(c.Relay.SetID, "other") }, "holds holds holds holds holds"},
		{"another set", func(_ *Run, _ *Kill, log *string) {
			*log = strings.Replace(*log, fmt.Sprintf("set=%d ", c.Relay.SetID), "set=99 ", 1)
		}, "holds fail holds holds holds"},
		{"no line in a cut log", func(r *Run, _ *Kill, log *string) {
			*log, r.Unread = "", map[string]string{kamailioLog: "the log is empty"}
		}, "holds void holds holds holds"},
		{"500 to ua-a", func(r *Run, k *Kill, _ *string) { refused500(r, k) }, "holds holds fail holds holds"},
		{"no quarantine", func(r *Run, _ *Kill, _ *string) { r.Quarantines = nil }, "holds holds holds fail holds"},
		{"another epoch's quarantine", func(r *Run, _ *Kill, _ *string) {
			r.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Epochs: []string{"ep-2"}}}}
		}, "holds holds holds fail holds"},
		{"gone before", func(_ *Run, k *Kill, _ *string) { k.Alive = false }, "holds holds holds holds void"},
		{"killed before the offer", func(_ *Run, k *Kill, _ *string) { k.From = k.From.Add(-time.Second) }, "holds holds holds holds void"},
		{"killed after the rollback", func(_ *Run, k *Kill, _ *string) { k.To = k.To.Add(time.Second) }, "holds holds holds holds void"},
		{"no record of the kill", func(r *Run, _ *Kill, _ *string) { r.Unread = map[string]string{killFile: "missing"} }, "holds holds holds holds void"},
	} {
		r, k, l := good, kill, log
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &k, &l)
		obs, _ := NG15Killed(r, k, l)
		var got []string
		for _, o := range obs {
			got = append(got, string(o.Result))
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %q, want %s: %q", tc.name, got, tc.want, obs)
		}
	}
}

// What Kamailio did wrong whatever the kill did fails the run, also when
// the kill was misplaced or has no record. A missing offer counts only when
// the record puts the kill after the re-INVITE. A block without a quarantine
// fails the run when kill.json says that a running relay was killed.
func TestNG15KilledVerdict(t *testing.T) {
	t.Parallel()
	good, kill, log, _ := ng15KilledRun(t)
	early := func(_ *Run, k *Kill) { k.From, k.To = k.From.Add(-time.Second), k.To.Add(-time.Second) }
	late := func(_ *Run, k *Kill) { k.From, k.To = k.From.Add(time.Second), k.To.Add(time.Second) }
	// What was read of a broken file counts for nothing.
	noRecord := func(r *Run, _ *Kill) { r.Unread = map[string]string{killFile: "broken"} }
	noTimes := func(r *Run, _ *Kill) { r.Unread = map[string]string{killTimesFile: "not in order"} }
	gone := func(_ *Run, k *Kill) { k.Alive = false }
	cut := func(r *Run, _ *Kill) { r.BridgeStderr = "" }
	earlyRollback := func(r *Run, _ *Kill) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
		r.Bridge[i].At = kill.From.Add(-2 * time.Millisecond)
		slices.SortStableFunc(r.Bridge, func(a, b capture.UDP) int { return a.At.Compare(b.At) })
	}
	noOffer := func(r *Run, _ *Kill) {
		drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("-2-c-ro")) })
	}
	noRollback := func(r *Run, _ *Kill) {
		drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	}
	noRelay := func(r *Run, _ *Kill) { r.Topology.Relays = nil }
	noQuarantine := func(r *Run, _ *Kill) { r.Quarantines = nil }
	noObjects := func(r *Run, _ *Kill) {
		r.Quarantines, r.Unread = nil, map[string]string{"blockquarantines.json": "missing"}
	}
	noINVITE := func(r *Run, _ *Kill) {
		drop(r, func(u capture.UDP) bool {
			return u.Src == uaASIP && bytes.Contains(u.Payload, []byte("CSeq: 2 INVITE"))
		})
	}
	restore := func(r *Run, _ *Kill) {
		i := slices.IndexFunc(r.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte("-2-c-ro")) })
		u := r.Bridge[i]
		u.Payload = append([]byte("x"), bytes.Replace(u.Payload, []byte("-2-c-ro"), []byte("-2-c-xo"), 1)...)
		r.Bridge = slices.Insert(r.Bridge, i+1, u)
	}
	otherEpoch := func(r *Run, _ *Kill) {
		for i, u := range r.Bridge {
			if bytes.Contains(u.Payload, []byte(rollbackCall)) {
				r.Bridge[i].Payload = bytes.Replace(u.Payload, []byte("4:ep-1"), []byte("4:ep-2"), 1)
			}
		}
	}
	for _, tc := range []struct {
		name      string
		edits     []func(*Run, *Kill)
		want, why string // the verdict and a part of its reasons
	}{
		{"good", nil, "PASS", ""},
		{"killed early", []func(*Run, *Kill){early}, "INVALID", "the kill did not fall between"},
		{"killed late", []func(*Run, *Kill){late}, "INVALID", "the kill did not fall between"},
		{"killed early and no rollback", []func(*Run, *Kill){noRollback, early}, "INVALID", "the kill did not fall between"},
		{"rollback before the refusal", []func(*Run, *Kill){earlyRollback}, "FAIL", "the rollback came 7ms before ua-b's refusal"},
		{"and no record of the kill", []func(*Run, *Kill){earlyRollback, noRecord}, "FAIL", "the rollback came 7ms before ua-b's refusal"},
		{"and a cut capture", []func(*Run, *Kill){earlyRollback, cut}, "INVALID", "the kill did not fall between"},
		{"no offer", []func(*Run, *Kill){noOffer}, "FAIL", "Kamailio sent no offer for the re-INVITE"},
		{"no offer in a cut capture", []func(*Run, *Kill){noOffer, cut}, "INVALID", "the kill did not fall between"},
		{"no offer and killed before the re-INVITE", []func(*Run, *Kill){noOffer, early}, "INVALID", "the kill did not fall between"},
		{"no offer and the relay gone before the kill", []func(*Run, *Kill){noOffer, gone}, "INVALID", "was gone before the kill"},
		{"no offer and no re-INVITE at Kamailio", []func(*Run, *Kill){noOffer, noINVITE}, "INVALID", "the kill did not fall between"},
		{"no offer and no times of the kill", []func(*Run, *Kill){noOffer, noTimes}, "INVALID", "kill-times.txt: not in order"},
		{"no quarantine and killed late", []func(*Run, *Kill){noQuarantine, late}, "FAIL", "no BlockQuarantine has the call's epoch"},
		{"no quarantine and killed early", []func(*Run, *Kill){noQuarantine, early}, "FAIL", "the kill did not fall between"},
		{"no quarantine and no times of the kill", []func(*Run, *Kill){noQuarantine, noTimes}, "FAIL", "no BlockQuarantine has the call's epoch"},
		{"no quarantine and no record of the kill", []func(*Run, *Kill){noQuarantine, noRecord}, "INVALID", "kill.json: broken"},
		{"no quarantine and the relay gone before the kill", []func(*Run, *Kill){noQuarantine, gone}, "INVALID", "was gone before the kill"},
		{"quarantines not read and killed late", []func(*Run, *Kill){noObjects, late}, "INVALID", "the kill did not fall between"},
		{"no relay in the topology", []func(*Run, *Kill){noRelay}, "INVALID", "neither is where the kill fell"},
		{"no relay in the topology, killed early and a 500 to ua-a", []func(*Run, *Kill){noRelay, early, refused500}, "INVALID", "neither is where the kill fell"},
		{"a restore and killed early", []func(*Run, *Kill){restore, early}, "FAIL", "the kill did not fall between"},
		{"and a cut capture", []func(*Run, *Kill){restore, early, cut}, "FAIL", "Kamailio restored the call's last exchange"},
		{"another epoch and killed late", []func(*Run, *Kill){otherEpoch, late}, "FAIL", "the rollback has dra-relay-epoch"},
	} {
		r, k := good, kill
		r.Bridge = slices.Clone(good.Bridge)
		for _, edit := range tc.edits {
			edit(&r, &k)
		}
		obs, _ := NG15Killed(r, k, log)
		v := g1.VariantRun{Observations: obs}
		v.Judge()
		if string(v.Verdict.Value) != tc.want || !strings.Contains(fmt.Sprint(v.Verdict.Reasons), tc.why) {
			t.Errorf("%s: %+v, want %s with %q", tc.name, v.Verdict, tc.want, tc.why)
		}
	}
}

// Every row of an empty directory is void, and the record of the kill and
// its times are read.
func TestReadNG15Killed(t *testing.T) {
	const sha = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	obs, _, err := ReadNG15Killed(t.TempDir(), sha, "g0b")
	if err != nil || len(obs) != 5 {
		t.Fatalf("ReadNG15Killed: %s, %v; want 5 rows", kinds(obs), err)
	}
	for _, o := range obs {
		if o.Result != "void" {
			t.Errorf("%s of an empty directory: %s %q, want it void", o.Kind, o.Result, o.Reasons)
		}
	}
	dir := t.TempDir()
	b, _ := json.Marshal(map[string]any{"comm": "voip-relay", "alive": false})
	for f, s := range map[string]string{killFile: string(b), killTimesFile: "1798300800.25 1798300800.5\n"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	obs, _, err = ReadNG15Killed(dir, sha, "g0b")
	if last := obs[len(obs)-1]; err != nil || !strings.Contains(fmt.Sprint(last.Reasons), "voip-relay was gone before the kill") {
		t.Errorf("a kill that found no process: %+v, %v", last, err)
	}
}

// The times of the kill are two in order and a newline.
func TestReadNG15KillTimes(t *testing.T) {
	const sha = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	for _, tc := range []struct {
		name, times string
		read        bool
	}{
		{"whole", "1798300800.250000000 1798300800.500000000\n", true},
		{"at once", "1798300800.250000000 1798300800.250000000\n", true},
		{"cut in the second", "1798300800.250000000 17983", false},
		{"cut at the newline", "1798300800.250000000 1798300800.500000000", false},
		{"cut after the first", "1798300800.250000000 ", false},
		{"not in order", "1798300800.500000000 1798300800.250000000\n", false},
		{"empty", "", false},
	} {
		dir := t.TempDir()
		for f, s := range map[string]string{killFile: `{"comm": "voip-relay", "alive": true}`, killTimesFile: tc.times} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		obs, _, err := ReadNG15Killed(dir, sha, "g0b")
		if err != nil {
			t.Fatal(err)
		}
		if got := !strings.Contains(fmt.Sprint(obs[len(obs)-1].Reasons), killTimesFile); got != tc.read {
			t.Errorf("%s: read %t, want %t: %+v", tc.name, got, tc.read, obs[len(obs)-1])
		}
	}
}

// A reply held past the gate's drain ends the relay after the rollback.
func TestNG15PastDrain(t *testing.T) {
	good, _, log, _ := ng15KilledRun(t)
	held := Kill{Held: true, Alive: true}
	for _, tc := range []struct {
		name string
		edit func(*Run, *Kill, *string)
		want string // ng15-ng, -unknown, -sip, -block and -precondition
	}{
		{"held", func(*Run, *Kill, *string) {}, "holds holds holds holds holds"},
		{"not held", func(_ *Run, k *Kill, _ *string) { k.Alive = false }, "holds holds holds holds void"},
		{"no hits read", func(r *Run, k *Kill, _ *string) {
			k.Alive, r.Unread = false, map[string]string{hitsFile: "missing"}
		}, "holds holds holds holds void"},
		{"no quarantine", func(r *Run, _ *Kill, _ *string) { r.Quarantines = nil }, "holds holds holds fail holds"},
		{"the outcome not logged", func(_ *Run, _ *Kill, log *string) { *log = "0(1) INFO: <script>: G2-READY\n" }, "holds fail holds holds holds"},
		{"a reply to the rollback", func(r *Run, _ *Kill, _ *string) { answerAfterRollback(r, "q0 d6:result2:oke") }, "fail holds holds holds holds"},
		{"a reply to a ping", func(r *Run, _ *Kill, _ *string) {
			answerAfterRollback(r, "p0 d6:result5:error12:error-reason32:NG request not sent within 500mse")
		}, "holds holds holds holds holds"},
	} {
		r, k, l := good, held, log
		tc.edit(&r, &k, &l)
		if obs, _ := NG15Killed(r, k, l); resultsOf(obs) != tc.want {
			t.Errorf("%s: %s, want %s: %+v", tc.name, resultsOf(obs), tc.want, obs)
		}
	}
}

// Without a rollback the gate has no reply to hold. That fails the run when
// the evidence is whole and Kamailio had a relay to ask.
func TestNG15PastDrainVerdict(t *testing.T) {
	good, _, log, _ := ng15KilledRun(t)
	without := func(parts ...string) func(*Run, *string) {
		return func(r *Run, _ *string) {
			drop(r, func(u capture.UDP) bool {
				return slices.ContainsFunc(parts, func(p string) bool { return bytes.Contains(u.Payload, []byte(p)) })
			})
		}
	}
	noRollback, noOffer := without(rollbackCall), without(rollbackCall, "-2-c-ro")
	cut := func(r *Run, _ *string) { r.BridgeStderr = "" }
	for _, tc := range []struct {
		name      string
		edits     []func(*Run, *string)
		want, why string // the verdict and a part of its reasons
	}{
		{"no rollback", []func(*Run, *string){noRollback}, "FAIL", "...-rb"},
		{"no rollback in a cut capture", []func(*Run, *string){noRollback, cut}, "INVALID", "the gate held no reply"},
		{"no rollback and no refusal", []func(*Run, *string){noRollback, without("SIP/2.0 488")}, "INVALID", "the gate held no reply"},
		{"no rollback and the relay disabled", []func(*Run, *string){noRollback, func(_ *Run, log *string) { *log = noneLeft + noProxies + *log }}, "INVALID", "the gate held no reply"},
		{"no rollback and a cut log", []func(*Run, *string){noRollback, func(r *Run, _ *string) {
			r.Unread = map[string]string{kamailioLog: "cut"}
		}}, "INVALID", "the gate held no reply"},
		{"no rollback and no hits read", []func(*Run, *string){noRollback, func(r *Run, _ *string) {
			r.Unread = map[string]string{hitsFile: "missing"}
		}}, "FAIL", "...-rb"},
		{"no offer", []func(*Run, *string){noOffer}, "FAIL", "Kamailio sent no offer for the re-INVITE"},
		{"no offer in a cut capture", []func(*Run, *string){noOffer, cut}, "INVALID", "the gate held no reply"},
	} {
		r, l := good, log
		r.Bridge = slices.Clone(good.Bridge)
		for _, edit := range tc.edits {
			edit(&r, &l)
		}
		obs, _ := NG15Killed(r, Kill{Held: true}, l)
		v := g1.VariantRun{Observations: obs}
		v.Judge()
		if string(v.Verdict.Value) != tc.want || !strings.Contains(fmt.Sprint(v.Verdict.Reasons), tc.why) {
			t.Errorf("%s: %+v, want %s with %q", tc.name, v.Verdict, tc.want, tc.why)
		}
	}
}

func TestReadNG15PastDrain(t *testing.T) {
	const sha = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	for hits, want := range map[string]string{
		fault.GateRollbackReplyHeld + " delay\n": "",
		fault.GateOfferReplyHeld + " delay\n":    "held no reply",
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, hitsFile), []byte(hits), 0o644); err != nil {
			t.Fatal(err)
		}
		obs, _, err := ReadNG15PastDrain(dir, sha, "g0b")
		if err != nil {
			t.Fatal(err)
		}
		if why := fmt.Sprint(obs[len(obs)-1].Reasons); strings.Contains(why, "held no reply") != (want != "") || strings.Contains(why, killFile) {
			t.Errorf("hits %q: %s, want %q and no kill", hits, why, want)
		}
	}
}
