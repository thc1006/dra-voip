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

package g0b

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// loadedModules has checkLoaded find all but missing.
func loadedModules(t *testing.T, missing string) {
	old := checkLoaded
	t.Cleanup(func() { checkLoaded = old })
	checkLoaded = func(need ...string) (runjson.Reason, error) {
		if slices.Contains(need, missing) {
			return runjson.Reason("precondition/kernel-module: " + missing + " not loaded"), nil
		}
		return "", nil
	}
}

// formalDelay is evenly spread over the formal runs' 80 to 220 ms.
func formalDelay(_ string, i int) time.Duration {
	return 80*time.Millisecond + time.Duration((float64(i)+0.5)/250*float64(140*time.Millisecond))
}

func TestStartUANetem(t *testing.T) {
	loadedModules(t, "")
	l, f := calibrationLab(t, formalDelay)
	dir := t.TempDir()
	stop, err := StartUANetem(t.Context(), testDeps(t, f), dir, "20261228T000000Z-a1b2", []string{"ua-a", "ua-b", "ua-a:4100", "ua-b:4100"})
	if err != nil {
		t.Fatal(err)
	}
	for tap, dst := range map[string]string{"lm-ua-1": "10.77.0.21", "lm-ua-2": "10.77.0.22"} {
		for _, port := range []string{"4000", "4100"} {
			// Any relay may send, so the filter has no source.
			if got := f.called("tc filter add dev " + tap + " parent 1: protocol ip prio 1 u32 match ip dst " + dst + "/32 match ip protocol 17 0xff match ip dport " + port + " 0xfffe "); len(got) != 1 {
				t.Errorf("filters on %s: %q, want one for %s:%s", tap, got, dst, port)
			}
		}
		if got := f.called("tc qdisc add dev " + tap + " parent 1:2 handle 20: netem limit 1000 delay 150ms 70ms"); len(got) != 1 || !l.attached[tap] {
			t.Errorf("netem on %s: %q, attached %v; want 150 ms with 70 ms of jitter", tap, got, l.attached[tap])
		}
	}
	if err := stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("stop() = %v, attached %v; want no netem left", err, l.attached)
	}
	var c netemCalibration
	var reads []tcRead
	if err := readJSON(filepath.Join(dir, netemCalibrationFile), &c); err != nil || !c.Accepted || c.DelayMs != 150 || c.JitterMs != 70 || len(c.Taps) != 4 {
		t.Errorf("calibration.json %+v, %v; want 150 and 70 ms accepted for two ports of two UAs", c, err)
	}
	if err := readJSON(filepath.Join(dir, tcQdiscFile), &reads); err != nil || len(reads) != 20 {
		t.Errorf("tc-qdisc.json has %d reads, %v; want five of each tap and port", len(reads), err)
	}
}

// A netem that did not start or hold is taken off, and never loads a module.
func TestStartUANetemFails(t *testing.T) {
	for _, tc := range []struct {
		name, missing, want string
		cut                 string // the context ends in this command, after its effect
		lab                 func(*tcLab)
		delay               func(string, int) time.Duration
	}{
		{name: "a module is missing", missing: "sch_netem", want: "sch_netem not loaded"},
		{name: "a tap has a qdisc", want: "lm-ua-2 has a fq_codel root qdisc", lab: func(l *tcLab) { l.other["lm-ua-2"] = "fq_codel" }},
		{name: "tc fails", want: "RTNETLINK answers", lab: func(l *tcLab) {
			l.fail = "sudo -n -- tc qdisc add dev lm-ua-1 parent 1:2 handle 20: netem limit 1000 delay 150ms 70ms"
		}},
		{name: "canceled in the first command", want: "context canceled", cut: "sudo -n -- tc qdisc replace dev lm-ua-1 root handle 1: htb"},
		{name: "no jitter", want: "from uniform in 80 to 220 ms", delay: func(string, int) time.Duration { return 150 * time.Millisecond }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loadedModules(t, tc.missing)
			if tc.delay == nil {
				tc.delay = formalDelay
			}
			l, f := calibrationLab(t, tc.delay)
			if tc.lab != nil {
				tc.lab(l)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			d := testDeps(t, f)
			d.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
				if ctx.Err() != nil {
					return nil, nil, ctx.Err()
				}
				out, stderr, err := f.exec(ctx, argv, stdin)
				if strings.Join(argv, " ") == tc.cut {
					cancel()
					err = ctx.Err()
				}
				return out, stderr, err
			}
			stop, err := StartUANetem(ctx, d, t.TempDir(), "20261228T000000Z-a1b2", []string{"ua-a"})
			if stop != nil || err == nil || !strings.Contains(err.Error(), tc.want) || l.attached["lm-ua-1"] {
				t.Errorf("StartUANetem() = %v, attached %v; want an error with %q and nothing attached", err, l.attached, tc.want)
			}
			if got := f.called("sudo -n -- tc "); tc.missing != "" && len(got) > 0 {
				t.Errorf("without a module it ran %q", got)
			}
		})
	}
}

// uaNetemRun writes the netem records of a run to dir: the calibration cal,
// and netem that sent, on each tap, what the calibration and n packets of
// the call make, and more. Each packet reaches its tap delay(i) after the
// bridge.
func uaNetemRun(t *testing.T, dir, cal string, n int, more int64, delay func(i int) time.Duration) {
	old := readCapture
	t.Cleanup(func() { readCapture = old })
	t0 := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	udps := map[string][]capture.UDP{}
	var reads []tcRead
	for tap, ua := range map[string]string{"lm-ua-1": "10.77.0.21:4000", "lm-ua-2": "10.77.0.22:4000"} {
		for i := range n {
			b := make([]byte, 172)
			b[0] = 0x80
			binary.BigEndian.PutUint16(b[2:], uint16(i))
			binary.BigEndian.PutUint32(b[4:], uint32(160*i))
			// The relay of the call is not the one that the calibration sent from.
			u := capture.UDP{At: t0.Add(time.Duration(i) * 20 * time.Millisecond), Src: netip.MustParseAddrPort("10.77.0.12:30000"), Dst: netip.MustParseAddrPort(ua), Payload: b}
			udps["bridge.pcap"] = append(udps["bridge.pcap"], u)
			u.At = u.At.Add(delay(i))
			udps["tap-"+tap+".pcap"] = append(udps["tap-"+tap+".pcap"], u)
		}
		for stage, sent := range map[string]int64{"calibrated": 250, "after-run": 250 + int64(n) + more} {
			reads = append(reads, tcRead{Stage: stage, Tap: tap, Qdisc: fmt.Sprintf(`[{"kind":"netem",%s,"packets":%d}]`, formalOptions, sent)})
		}
	}
	readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
		if got, ok := udps[filepath.Base(p)]; ok {
			return got, capture.Stats{}, nil
		}
		return nil, capture.Stats{}, errors.New("no such capture")
	}
	b, err := json.Marshal(reads)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, tcQdiscFile), string(b))
	if cal != "" {
		writeFile(t, filepath.Join(dir, netemCalibrationFile), cal)
	}
}

// formalOptions are those that tc prints for FormalNetem.
const formalOptions = `"options":{"limit":1000,"delay":{"delay":0.15,"jitter":0.07,"correlation":0},"seed":1,"ecn":false,"gap":0}`

// Both reads of a tap show the formal netem, whatever the calibration says.
func TestUANetemChecksOptions(t *testing.T) {
	dir := t.TempDir()
	uaNetemRun(t, dir, `{"delayMs":150,"jitterMs":70,"accepted":true}`, 1000, 0, func(i int) time.Duration { return formalDelay("", i%250) })
	b, err := os.ReadFile(filepath.Join(dir, tcQdiscFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ stage, old, new string }{
		{"calibrated", `0.15,`, `0.06,`},
		{"after-run", `0.15,`, `0.06,`},
		{"calibrated", `0.07,`, `0.02,`},
		{"after-run", `0.07,`, `0.02,`},
		{"calibrated", `"options"`, `"other"`},
		{"after-run", `"options"`, `"other"`},
	} {
		var reads []tcRead
		if err := json.Unmarshal(b, &reads); err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(reads, func(r tcRead) bool { return r.Stage == tc.stage && r.Tap == "lm-ua-2" })
		reads[i].Qdisc = strings.Replace(reads[i].Qdisc, tc.old, tc.new, 1)
		changed, err := json.Marshal(reads)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, tcQdiscFile), string(changed))
		if got := UANetemChecks(dir, []string{"ua-a", "ua-b"}); len(got) != 1 || !strings.Contains(string(got[0]), "execution/netem: lm-ua-2: tc printed netem ") {
			t.Errorf("%s read with %s for %s: UANetemChecks() = %q, want lm-ua-2's netem", tc.stage, tc.new, tc.old, got)
		}
	}
}

func TestUANetemChecks(t *testing.T) {
	const cal = `{"delayMs":150,"jitterMs":70,"accepted":true}`
	spread := func(i int) time.Duration { return formalDelay("", i%250) }
	// first has the first n packets take d.
	first := func(n int, d time.Duration) func(int) time.Duration {
		return func(i int) time.Duration {
			if i < n {
				return d
			}
			return spread(i)
		}
	}
	for _, tc := range []struct {
		name, cal string
		n         int
		more      int64
		delay     func(int) time.Duration
		want      string
	}{
		{"held", cal, 1000, 0, spread, ""},
		{"M06's 3,700 s", cal, 185000, 0, spread, ""},
		{"no record", "", 1000, 0, spread, "calibration.json: no such file"},
		{"not accepted", strings.Replace(cal, "true", "false", 1), 1000, 0, spread, "did not hold"},
		{"another delay", strings.Replace(cal, "150", "100", 1), 1000, 0, spread, "DelayMs:100"},
		{"another jitter", strings.Replace(cal, "70", "140", 1), 1000, 0, spread, "JitterMs:140"},
		{"netem sent others", cal, 1000, 1, spread, "lm-ua-1: netem sent 1001 datagrams"},
		{"no delay", cal, 1000, 0, func(int) time.Duration { return 50 * time.Microsecond }, "lm-ua-2: to 10.77.0.22:4000, 1000 of 1000 delays are not in 80 to 221 ms"},
		{"one in 100 late", cal, 1000, 0, first(10, 230*time.Millisecond), ""},
		{"more are late", cal, 1000, 0, first(11, 230*time.Millisecond), "11 of 1000 delays"},
		{"more are early", cal, 1000, 0, first(11, 79*time.Millisecond), "11 of 1000 delays"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			uaNetemRun(t, dir, tc.cal, tc.n, tc.more, tc.delay)
			got := fmt.Sprint(UANetemChecks(dir, []string{"ua-a", "ua-b"}))
			if (got == "[]") != (tc.want == "") || !strings.Contains(got, tc.want) || strings.Contains(got, dir) {
				t.Errorf("UANetemChecks() = %s, want %q", got, tc.want)
			}
		})
	}
	// Without the call's captures, or all RTP in them, nothing shows its delays.
	dir := t.TempDir()
	uaNetemRun(t, dir, cal, 1000, 0, spread)
	whole := readCapture
	for _, tc := range []struct {
		lost string
		keep int // of its packets
		err  error
		want string
	}{
		{"bridge.pcap", 0, errors.New("cut short"), "cut short"},
		{"tap-lm-ua-1.pcap", 0, errors.New("cut short"), "lm-ua-1: cut short"},
		{"bridge.pcap", 0, nil, "lm-ua-1: to 10.77.0.21:4000, no RTP is on the bridge and the tap"},
		{"bridge.pcap", 1999, nil, "the bridge's capture has 999 RTP packets to 10.77.0.2"},
	} {
		readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
			udps, st, err := whole(p)
			if filepath.Base(p) == tc.lost {
				return udps[:tc.keep], st, tc.err
			}
			return udps, st, err
		}
		if got := fmt.Sprint(UANetemChecks(dir, []string{"ua-a", "ua-b"})); !strings.Contains(got, tc.want) {
			t.Errorf("%d packets of %s with %v: UANetemChecks() = %s, want %q", tc.keep, tc.lost, tc.err, got, tc.want)
		}
	}
}

// Only the UAs named with a port have netem there, also beside another UA of
// the same tap.
func TestUATaps(t *testing.T) {
	taps, err := uaTaps(topology.G0b(), []string{"ua-a", "ua-c", "ua-a:4100"})
	var got []string
	for _, tp := range taps {
		got = append(got, fmt.Sprintf("%s %s:%d", tp.Tap, tp.Dst, tp.Port))
	}
	if want := []string{"lm-ua-1 10.77.0.21:4000", "lm-ua-1 10.77.0.23:4000", "lm-ua-1 10.77.0.21:4100"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("uaTaps() = %q, %v; want %q", got, err, want)
	}
	for _, ua := range []string{"ua-a:", "ua-a:0", "ua-a:69636", "ua-a:4100:1", "ua-x"} {
		if taps, err := uaTaps(topology.G0b(), []string{ua}); err == nil {
			t.Errorf("uaTaps(%q) = %v, want an error", ua, taps)
		}
	}
}

// Two calls of the same UAs, the second at lab.SecondRTPPort, are each held
// to the netem.
func TestUANetemChecksSecondPort(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sent  int64 // of the second call's packets, through netem on each tap
		calls int
		want  string
	}{
		{"both under netem", 1000, 2, ""},
		{"the second without", 0, 2, "lm-ua-1: to 10.77.0.21:4100, 1000 of 1000 delays are not in 80 to 221 ms"},
		{"no second call", 0, 1, "lm-ua-2: to 10.77.0.22:4100, no RTP is on the bridge and the tap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			uaNetemRun(t, dir, `{"delayMs":150,"jitterMs":70,"accepted":true}`, 1000, tc.sent, func(i int) time.Duration { return formalDelay("", i%250) })
			one := readCapture
			readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
				udps, st, err := one(p)
				if tc.calls == 1 {
					return udps, st, err
				}
				second := udps
				if tc.sent == 0 { // each tap has them when the bridge does
					second, _, _ = one("bridge.pcap")
				}
				all := slices.Clone(udps)
				for _, u := range second {
					if u.Dst.Addr() == udps[0].Dst.Addr() || filepath.Base(p) == "bridge.pcap" {
						u.Dst = netip.AddrPortFrom(u.Dst.Addr(), lab.SecondRTPPort)
						all = append(all, u)
					}
				}
				return all, st, err
			}
			got := fmt.Sprint(UANetemChecks(dir, []string{"ua-a", "ua-b", "ua-a:4100", "ua-b:4100"}))
			if (got == "[]") != (tc.want == "") || !strings.Contains(got, tc.want) {
				t.Errorf("UANetemChecks() = %s, want %q", got, tc.want)
			}
		})
	}
}
