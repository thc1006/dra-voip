//go:build g0a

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

package kamailiocfg_test

import (
	"crypto/md5"
	"fmt"
	"maps"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// record returns the items of the termination evidence record of call.
func (k *g2) record(call string) map[string]string {
	k.t.Helper()
	h := fmt.Sprintf("%x:", md5.Sum([]byte(call)))
	got := map[string]string{}
	for _, e := range rpcStructs(k.kamcmd("htable.dump", "evd")) {
		if item, ok := strings.CutPrefix(e["name"], h); ok {
			got[item] = e["value"]
		}
	}
	return got
}

// A call's record is written before its INVITE goes out, once the call is
// counted for its Claim UID and epoch. Another initial INVITE with the
// same Call-ID gets 400 and no offer.
func TestG2CallRecord(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	k.invite("record-call", "callee@"+callee)
	recv(t, b.got, "offer")
	got := k.record("record-call")
	// What the callee's 486 proves is recorded apart.
	delete(got, "tt")
	delete(got, "ee")
	want := map[string]string{"ep": "1:claim-1:ep-1:record-call", "ft": "f-record-call", "cs": "1", "ea": callee}
	if ca := got["ca"]; strings.HasPrefix(ca, "127.0.0.1:") {
		want["ca"] = ca
	}
	if !maps.Equal(got, want) {
		t.Errorf("record of the call: %v, want %v and the caller's 127.0.0.1 address as ca", got, want)
	}

	_, m := k.request("INVITE again", func(me string) string {
		return strings.Replace(inviteRequest(me, "record-call", "callee@"+callee, offer), "z9hG4bK-record-call", "z9hG4bK-again", 1)
	})
	if m.Status != 400 {
		t.Errorf("second INVITE of the Call-ID: final response %d, want 400", m.Status)
	}
	if len(b.got) != 0 {
		t.Errorf("the second INVITE got an offer:\n%s", <-b.got)
	}
	if n := rpcStructs(k.kamcmd("htable.get", "evn", "s:claim-1:ep-1")); len(n) != 1 || n[0]["value"] != "1" {
		t.Errorf("calls counted for claim-1 and ep-1: %v, want 1", n)
	}
}

// The callee's final failure under its first To tag is evidence that an
// early call ended; one from any other address is not. A 2xx confirms the
// call even when it is dropped.
func TestG2EarlyEvidence(t *testing.T) {
	b := newNGBackend(t, false)
	k := startG2(t, b.sock(1))
	k.open(map[int]string{1: "1:1:claim-1:ep-1"})
	callee, _ := newCallee(t, "", 486)
	k.invite("early-evidence", "callee@"+callee)
	got := k.record("early-evidence")
	if _, err := strconv.ParseUint(got["ee"], 10, 64); err != nil || got["tt"] != "callee" || got["cf"] != "" {
		t.Errorf("record after the callee's 486: %v, want tt callee, ee a time and no cf", got)
	}

	// The INVITE goes to one address and the 486 comes from another.
	to, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = to.Close() }()
	other, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	go func() {
		buf := make([]byte, 65535)
		n, from, err := to.ReadFromUDP(buf)
		if err != nil {
			return
		}
		head, _, _ := strings.Cut(string(buf[:n]), "\r\n\r\n")
		resp := "SIP/2.0 486 Busy Here\r\n"
		for _, l := range strings.Split(head, "\r\n")[1:] {
			name, _, _ := strings.Cut(l, ":")
			switch strings.ToLower(name) {
			case "via", "from", "call-id", "cseq":
				resp += l + "\r\n"
			case "to":
				resp += l + ";tag=other\r\n"
			}
		}
		_, _ = other.WriteToUDP([]byte(resp+"Content-Length: 0\r\n\r\n"), from)
	}()
	if _, m := k.invite("early-other", "callee@"+to.LocalAddr().String()); m.Status != 486 {
		t.Errorf("INVITE answered from another address: final response %d, want 486", m.Status)
	}
	if got := k.record("early-other"); got["tt"] != "" || got["ee"] != "" {
		t.Errorf("record after a 486 from another address: %v, want no tt and no ee", got)
	}

	b.failAnswer.Store(true)
	callee, _ = newCallee(t, "", 200)
	k.untilEarly = true
	k.invite("early-confirmed", "callee@"+callee)
	if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-DROP 2xx-first-answer-failed tt=callee ci=early-confirmed", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := k.record("early-confirmed"); got["cf"] != "1" || got["tt"] != "callee" || got["ee"] != "" {
		t.Errorf("record after a dropped 2xx: %v, want cf 1, tt callee and no ee", got)
	}
}
