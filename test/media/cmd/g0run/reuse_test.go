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

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mediacapture "github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// reuseUDPs is a run on the network net: ua-b goes on sending to call c1's
// relay port after c2 got it, and relay-1 sends one of its packets on to
// ua-c and one to ua-d.
func reuseUDPs(net string) []mediacapture.UDP {
	udp := func(s int, src, dst string, payload []byte) mediacapture.UDP {
		return mediacapture.UDP{At: time.Unix(int64(s), 0), Src: netip.MustParseAddrPort(src), Dst: netip.MustParseAddrPort(dst), Payload: payload}
	}
	sip := func(start, id string, port int) []byte {
		body := ""
		if port > 0 {
			body = fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %[1]s11\r\ns=-\r\nc=IN IP4 %[1]s11\r\nt=0 0\r\nm=audio %[2]d RTP/AVP 0\r\n", net, port)
		}
		return fmt.Appendf(nil, "%s\r\nCall-ID: %s\r\nCSeq: 1 INVITE\r\nFrom: <sip:a@x>;tag=1\r\nTo: <sip:b@x>\r\nContent-Type: application/sdp\r\nContent-Length: %d\r\n\r\n%s",
			start, id, len(body), body)
	}
	rtp := []byte{0x80, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0xb}
	return []mediacapture.UDP{
		udp(0, net+"5:5060", net+"22:5060", sip("INVITE sip:b@x SIP/2.0", "c1", 20000)),
		udp(1, net+"22:4000", net+"11:20000", rtp),
		udp(10, net+"5:5060", net+"24:5060", sip("INVITE sip:d@x SIP/2.0", "c2", 20000)),
		udp(12, net+"22:4000", net+"11:20000", rtp),
		udp(12, net+"11:20002", net+"23:4000", rtp),
		udp(13, net+"11:20000", net+"24:4000", rtp),
		udp(15, net+"5:5060", net+"24:5060", sip("BYE sip:d@x SIP/2.0", "c2", 0)),
	}
}

func TestReuse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var got []string
	var fail error
	udps := reuseUDPs("10.77.10.")
	pcap := pcapOf(t, udps)
	reuseRun = func(_ context.Context, _ *containers.Runtime, _ g0a.Tcpdump, dir, runID string, c, later g0a.Call, offer, answer []string, max int, nftclock string, done func([]mediacapture.UDP) bool) (g0a.Session, error) {
		got = []string{c.Caller + " " + c.Callee + " " + c.Duration.String(), later.Caller + " " + later.Callee + " " + later.Duration.String(),
			strings.Join(offer, ","), strings.Join(answer, ","), time.Duration(max).String(), nftclock}
		if done(nil) || !done(udps) {
			return g0a.Session{}, errors.New("done before any call, or not after the reuse")
		}
		// ua-c heard ua-b's tone at a quarter of its amplitude.
		rec := tone.Sine(tone.Frequencies[1], g0a.ToneAmplitude/4, 0, 8000, 16000)
		writeCapture(t, dir, pcap, len(udps), 0)
		for _, f := range []string{"ua-c/out/rec.wav", "ua-d/out/rec.wav"} {
			if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
				return g0a.Session{}, err
			}
		}
		err := errors.Join(os.WriteFile(filepath.Join(dir, g0a.RunIDFile), []byte(runID+"\n"), 0o644),
			wav.Write(filepath.Join(dir, "ua-c/out/rec.wav"), 8000, rec),
			wav.Write(filepath.Join(dir, "ua-d/out/rec.wav"), 8000, make([]int16, 16000)))
		return g0a.Session{}, errors.Join(err, fail)
	}
	t.Cleanup(func() { reuseRun = g0a.RunReuse })
	root := t.TempDir()
	code, stdout, stderr := run2("reuse", "-out-root", root, "-offer", "strict-source", "-answer", "strict-source endpoint-learning-off", "-max", "9", "-nftclock", "nft")
	abs, _ := filepath.Abs("nft")
	want := []string{"ua-a ua-b 10s", "ua-c ua-d 5s", "strict-source", "strict-source,endpoint-learning-off", "9ns", abs}
	if code != 0 || !slices.Equal(got, want) || stderr != "" {
		t.Fatalf("exit %d, stderr %q, ran %q; want 0 and %q", code, stderr, got, want)
	}
	dir, out, _ := strings.Cut(stdout, "\n")
	b, err := os.ReadFile(filepath.Join(dir, "reuse.json"))
	if err != nil || string(b) != out {
		t.Fatalf("reuse.json %q, %v; want stdout's %q", b, err, out)
	}
	var r reuseOut
	if err := json.Unmarshal(b, &r); err != nil || !r.Heard || r.Levels["ua-d"] > 0.01 || r.Levels["ua-c"] < 0.2 || r.Levels["ua-c"] > 0.3 ||
		r.Reuse == nil || r.Reuse.Later.CallID != "c2" || r.Stale != 1 || r.Forwarded != 2 || r.NotCovered != "" || !slices.Equal(r.OfferFlags, []string{"strict-source"}) || !slices.Equal(r.AnswerFlags, []string{"strict-source", "endpoint-learning-off"}) {
		t.Errorf("reuse.json %s, %v; want c2 reusing c1's port, 1 stale, 2 forwarded, ua-b's tone heard at ua-c only, the flags", b, err)
	}

	// The same run on the lab, read by -dir.
	lab := t.TempDir()
	labUDPs := reuseUDPs("10.77.0.")
	writeCapture(t, lab, pcapOf(t, labUDPs), len(labUDPs), 0)
	for _, ua := range []string{"ua-c", "ua-d"} {
		if err := os.CopyFS(filepath.Join(lab, ua), os.DirFS(filepath.Join(dir, ua))); err != nil {
			t.Fatal(err)
		}
	}
	code, stdout, stderr = run2("reuse", "-dir", lab, "-g2", pairG2(t))
	var l reuseOut
	if err := json.Unmarshal([]byte(stdout), &l); code != 0 || err != nil || l.Reuse == nil || l.Stale != 1 || l.Forwarded != 2 || !l.Heard || l.OldPort.Addr().String() != "10.77.0.11" {
		t.Errorf("the lab run: exit %d, stdout %q, stderr %q, %v; want the reuse on 10.77.0.11, heard", code, stdout, stderr, err)
	}

	pcap = pcap[:len(pcap)-3]
	code, stdout, stderr = run2("reuse", "-out-root", root)
	dir, _, _ = strings.Cut(stdout, "\n")
	if _, err := os.Stat(filepath.Join(dir, "reuse.json")); code != 1 || !strings.Contains(stderr, "g0run reuse: bridge.pcap ends inside a record") || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("cut capture: exit %d, stderr %q, reuse.json %v; want 1, the cut and no reuse.json", code, stderr, err)
	}
	fail = errors.New("no capture")
	if code, _, stderr := run2("reuse", "-out-root", root); code != 1 || !strings.Contains(stderr, "g0run reuse: no capture") || got[2] != "" || got[3] != "" || got[4] != "80ns" {
		t.Errorf("failed run: exit %d, stderr %q, ran %q; want 1, the error, no flags and 80 calls", code, stderr, got)
	}
	for _, args := range [][]string{{"reuse"}, {"reuse", "-out-root", root, "extra"}, {"reuse", "-out-root", root, "-max", "0"},
		{"reuse", "-dir", lab}, {"reuse", "-out-root", root, "-g2", lab}, {"reuse", "-out-root", root, "-dir", lab, "-g2", lab}, {"reuse", "-dir", lab, "-g2", lab, "-max", "80"}} {
		if code, _, stderr := run2(args...); code != 2 || !strings.Contains(stderr, "usage: g0run reuse -out-root DIR") {
			t.Errorf("g0run %q: exit %d, stderr %q; want 2 and the usage", args, code, stderr)
		}
	}
}
