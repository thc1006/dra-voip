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

package g0a

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var sipD = netip.MustParseAddrPort("10.77.10.24:5060")

// forkSteps is sipSteps with Kamailio forking the INVITE to ua-d, which
// rings until Kamailio cancels its branch after ua-b's 200.
func forkSteps() []sipStep {
	msg := func(start, cseq string) []byte { return sipMsg(start, cseq, "c1", "ua-a", "") }
	s := slices.Insert(sipSteps(), stepOKToA+1,
		sipStep{sipKam, sipD, msg("CANCEL sip:ua-b@10.77.10.22 SIP/2.0", "1 CANCEL")},
		sipStep{sipD, sipKam, msg("SIP/2.0 200 OK", "1 CANCEL")},
		sipStep{sipD, sipKam, msg("SIP/2.0 487 Request Terminated", "1 INVITE")},
		sipStep{sipKam, sipD, msg("ACK sip:ua-b@10.77.10.22 SIP/2.0", "1 ACK")})
	return slices.Insert(s, stepInviteB+1,
		sipStep{sipKam, sipD, sipMsg("INVITE sip:ua-b@10.77.10.22 SIP/2.0", "1 INVITE", "c1", "ua-a", sdp("10.77.10.11", 20004))},
		sipStep{sipD, sipKam, msg("SIP/2.0 180 Ringing", "1 INVITE")},
		sipStep{sipKam, sipA, msg("SIP/2.0 180 Ringing", "1 INVITE")})
}

// forkCmd is an NG command of call c1 naming via-branch via.
func forkCmd(cmd, via string) string {
	return fmt.Sprintf("d7:call-id2:c17:command%d:%s10:via-branch%d:%se", len(cmd), cmd, len(via), via)
}

// forkNG is Kamailio's NG traffic for the call forked to ua-d: an offer
// per branch, ua-b's answer, the delete of ua-d's branch and the call's.
func forkNG() []capture.UDP {
	return slices.Concat(
		ngAt(2*time.Second, "o1", forkCmd("offer", "z9b"), ngOK), ngAt(3*time.Second, "o2", forkCmd("offer", "z9d"), ngOK),
		ngAt(6*time.Second, "a1", forkCmd("answer", "z9b"), ngOK), ngAt(7*time.Second, "b1", forkCmd("delete", "z9d"), ngOK),
		ngAt(15*time.Second, "d1", ngCmd("delete"), ngOK))
}

// ngAt is command cmd to relay-1 and its reply, both d after the INVITE.
func ngAt(d time.Duration, cookie, cmd, reply string) []capture.UDP {
	us := []capture.UDP{ng(ngKam, ngRelay1, cookie, cmd), ng(ngRelay1, ngKam, cookie, reply)}
	us[0].At, us[1].At = sipT0.Add(d), sipT0.Add(d)
	return us
}

func forkBranch(steps []sipStep, ngs, tap []capture.UDP) map[string]error {
	return failed(ForkBranch(append(sipFlow(steps), ngs...), tap, topology.G0a(), m01, "ua-d"))
}

func TestForkBranch(t *testing.T) {
	tap := []capture.UDP{{Src: sipKam, Dst: sipD, Payload: forkSteps()[stepInviteB+1].msg}}
	if f := forkBranch(forkSteps(), forkNG(), tap); len(f) > 0 {
		t.Errorf("failed: %v", f)
	}
	progress := append(forkSteps(), sipStep{sipD, sipKam, sipMsg("SIP/2.0 183 Session Progress", "1 INVITE", "c1", "ua-a", "")})
	if f := forkBranch(progress, forkNG(), tap); len(f) > 0 {
		t.Errorf("with a 183 too: failed: %v", f)
	}
	relay, d := netip.MustParseAddrPort("10.77.10.11:20004"), netip.MustParseAddrPort("10.77.10.24:4000")
	media := append(slices.Clone(tap), capture.UDP{Src: relay, Dst: d}, capture.UDP{Src: d, Dst: relay})
	wantFailed(t, forkBranch(forkSteps(), forkNG(), media), "fork no media", "2 datagrams to or from ua-d")
	if f := forkBranch(forkSteps(), nil, tap); len(f) != 1 || !errors.Is(f["fork ng deleted"], ErrForkMissing) {
		t.Errorf("without NG: failed %v, want only fork ng deleted with %v", f, ErrForkMissing)
	}
	f := failed(ForkBranch(forkNG(), tap, topology.G0a(), m01, "ua-d"))
	wantOnly(t, f, "fork sip canceled", "fork ng deleted", "fork no media")
	for name, err := range f {
		if !errors.Is(err, ErrForkInput) {
			t.Errorf("without SIP: %s failed with %v, want %v", name, err, ErrForkInput)
		}
	}
	f = failed(ForkBranch(forkNG(), media, topology.G0a(), m01, "ua-d"))
	if err := f["fork no media"]; err == nil || errors.Is(err, ErrForkInput) {
		t.Errorf("without SIP, with media: fork no media failed with %v, want the media", err)
	}
}

func TestForkBranchCanceled(t *testing.T) {
	drop := func(start string) []sipStep {
		return slices.DeleteFunc(forkSteps(), func(s sipStep) bool {
			return (s.src == sipD || s.dst == sipD) && bytes.HasPrefix(s.msg, []byte(start))
		})
	}
	answered := forkSteps()
	i := slices.IndexFunc(answered, func(s sipStep) bool { return bytes.HasPrefix(s.msg, []byte("SIP/2.0 487")) })
	answered[i].msg = sipMsg("SIP/2.0 200 OK", "1 INVITE", "c1", "ua-a", sdp("10.77.10.24", 4000))
	both := append(forkSteps(), answered[i])
	declined := forkSteps()
	declined[i].msg = sipMsg("SIP/2.0 603 Decline", "1 INVITE", "c1", "ua-a", "")
	otherCSeq := forkSteps()
	i = slices.IndexFunc(otherCSeq, func(s sipStep) bool { return s.dst == sipD && bytes.HasPrefix(s.msg, []byte("CANCEL ")) })
	otherCSeq[i].msg = sipMsg("CANCEL sip:ua-b@10.77.10.22 SIP/2.0", "2 CANCEL", "c1", "ua-a", "")
	for _, tc := range []struct {
		name  string
		steps []sipStep
		want  string
	}{
		{"no INVITE", drop("INVITE "), "no INVITE between 10.77.10.5:5060 and 10.77.10.24:5060"},
		{"no 180", drop("SIP/2.0 180"), "no 180 between"},
		{"no CANCEL", drop("CANCEL "), "no CANCEL between"},
		{"no 487", drop("SIP/2.0 487"), "no 487 between"},
		{"answered", answered, "10.77.10.24:5060 answered the INVITE with 200"},
		{"answered beside the 487", both, "10.77.10.24:5060 answered the INVITE with 200"},
		{"declined", declined, "10.77.10.24:5060 answered the INVITE with 603"},
		{"CANCEL of another CSeq", otherCSeq, "no CANCEL between"},
		{"unparsed SIP", append(forkSteps(), sipStep{sipKam, sipD, []byte("not SIP")}), "SIP datagrams that did not parse: 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantFailed(t, forkBranch(tc.steps, forkNG(), nil), "fork sip canceled", tc.want)
		})
	}
}

func TestForkBranchDeleted(t *testing.T) {
	// set replaces the datagram of cookie, request or reply, with body.
	set := func(cookie string, reply bool, body string) []capture.UDP {
		ngs := forkNG()
		i := slices.IndexFunc(ngs, func(u capture.UDP) bool {
			return bytes.HasPrefix(u.Payload, []byte(cookie+" ")) && (u.Src == ngRelay1) == reply
		})
		ngs[i].Payload = []byte(cookie + " " + body)
		return ngs
	}
	without := func(cookie string) []capture.UDP {
		return slices.DeleteFunc(forkNG(), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte(cookie+" ")) })
	}
	ua := netip.MustParseAddrPort("10.77.10.21:34567")
	for _, tc := range []struct {
		name string
		ngs  []capture.UDP
		want string
	}{
		{"no branch delete", without("b1"), "no delete of via-branch z9d that relay-1 replied ok to"},
		{"branch delete failed", set("b1", true, "d6:result5:errore"), "no delete of via-branch z9d"},
		{"branch delete from a UA", append(without("b1"), ng(ua, ngRelay1, "b1", forkCmd("delete", "z9d")), ng(ngRelay1, ngKam, "b1", ngOK)),
			"no delete of via-branch z9d"},
		{"branch delete ok to a UA", append(without("b1"), ng(ngKam, ngRelay1, "b1", forkCmd("delete", "z9d")), ng(ngRelay1, ua, "b1", ngOK)),
			"no delete of via-branch z9d"},
		{"branch delete ok from relay-2", append(without("b1"), ng(ngKam, ngRelay1, "b1", forkCmd("delete", "z9d")), ng(ngRelay2, ngKam, "b1", ngOK)),
			"no delete of via-branch z9d"},
		{"branch delete to relay-2", append(without("b1"), ng(ngKam, ngRelay2, "b1", forkCmd("delete", "z9d")), ng(ngRelay1, ngKam, "b1", ngOK)),
			"no delete of via-branch z9d"},
		{"branch delete before the answer", append(without("b1"), ngAt(5*time.Second, "b1", forkCmd("delete", "z9d"), ngOK)...),
			"no delete of via-branch z9d within 2s of the ok to the answer"},
		{"branch delete 2.1 s after the answer", append(without("b1"), ngAt(8100*time.Millisecond, "b1", forkCmd("delete", "z9d"), ngOK)...),
			"no delete of via-branch z9d within 2s of the ok to the answer"},
		{"branch delete after the BYE", append(without("b1"), ngAt(15*time.Second, "b1", forkCmd("delete", "z9d"), ngOK)...),
			"no delete of via-branch z9d within 2s of the ok to the answer"},
		{"branch delete ok after the BYE", append(set("b1", true, "d6:result5:errore"), ngAt(15*time.Second, "b2", forkCmd("delete", "z9d"), ngOK)...),
			"no delete of via-branch z9d that relay-1 replied ok to before the BYE"},
		{"answer refused", set("a1", true, "d6:result5:errore"), "no ok of relay-1 to the answer of via-branch z9b"},
		{"answered branch deleted", set("b1", false, forkCmd("delete", "z9b")), "names via-branch z9b, which answered"},
		{"both branches deleted", append(forkNG(), ng(ngKam, ngRelay1, "b2", forkCmd("delete", "z9b"))), "names via-branch z9b, which answered"},
		{"one offer", without("o2"), `via-branches ["z9b"], want two`},
		{"one via-branch", set("o2", false, forkCmd("offer", "z9b")), `via-branches ["z9b"], want two`},
		// Else the call's delete, which names no via-branch, would count.
		{"offer without via-branch", set("o2", false, ngCmd("offer")), `via-branches ["z9b"], want two`},
		{"answer of no offer", set("a1", false, forkCmd("answer", "z9x")), "no answer to relay-1 names one of"},
		{"branch delete of another call", set("b1", false, "d7:call-id2:c27:command6:delete10:via-branch3:z9de"), "no delete of via-branch z9d"},
		{"third offer", append(forkNG(), ng(ngKam, ngRelay1, "o3", forkCmd("offer", "z9x")), ng(ngRelay1, ngKam, "o3", ngOK)),
			`via-branches ["z9b" "z9d" "z9x"], want two`},
		{"no offer", slices.DeleteFunc(forkNG(), func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("o")) }), "via-branches [], want two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantFailed(t, forkBranch(forkSteps(), tc.ngs, nil), "fork ng deleted", tc.want)
		})
	}
	// The other branch answered, and its partner was deleted.
	ngs := set("a1", false, forkCmd("answer", "z9d"))
	i := slices.IndexFunc(ngs, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("b1 ")) })
	ngs[i].Payload = []byte("b1 " + forkCmd("delete", "z9b"))
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("z9d answered, z9b deleted: failed %v", f)
	}
	// The relay refused the branch delete and took the next one.
	ngs = append(set("b1", true, "d6:result5:errore"), ngAt(12*time.Second, "b2", forkCmd("delete", "z9d"), ngOK)...)
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("z9d deleted again after a refusal: failed %v", f)
	}
	// Kamailio sent the branch delete again, and the relay's ok to the first
	// one came after the BYE.
	ngs = append(without("b1"), ngAt(7*time.Second, "b1", forkCmd("delete", "z9d"), ngOK)...)
	ngs[len(ngs)-1].At = sipT0.Add(15 * time.Second)
	ngs = append(ngs, ngAt(8*time.Second, "b2", forkCmd("delete", "z9d"), ngOK)...)
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("z9d deleted twice, the first ok late: failed %v", f)
	}
	// The answer or the relay's ok to it was lost on the way, and Kamailio
	// sent the answer again 1.5 s later.
	again := append(without("a1"), ngAt(5500*time.Millisecond, "a1", forkCmd("answer", "z9b"), ngOK)...)
	again = append(again, ngAt(7*time.Second, "a1", forkCmd("answer", "z9b"), ngOK)...)
	ngs = slices.DeleteFunc(again, func(u capture.UDP) bool { return bytes.HasPrefix(u.Payload, []byte("b1 ")) })
	ngs = append(ngs, ngAt(7900*time.Millisecond, "b1", forkCmd("delete", "z9d"), ngOK)...)
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("the ok to the answer lost: failed %v", f)
	}
	ngs = slices.DeleteFunc(ngs, func(u capture.UDP) bool {
		return u.At.Equal(sipT0.Add(5500*time.Millisecond)) && u.Src == ngRelay1
	})
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("the answer lost: failed %v", f)
	}
	// Neither a re-INVITE's answer nor the call's delete names a via-branch.
	ngs = append(forkNG(), ng(ngKam, ngRelay1, "a2", ngCmd("answer")), ng(ngRelay1, ngKam, "a2", ngOK))
	if f := forkBranch(forkSteps(), ngs, nil); len(f) > 0 {
		t.Errorf("answer without a via-branch: failed %v", f)
	}
}
