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
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

var testCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 20 * time.Second}

func TestNetemTaps(t *testing.T) {
	relay, ua1, ua2 := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.21"), netip.MustParseAddr("10.77.0.22")
	for _, tc := range []struct {
		variant string
		purpose string
		want    []netemTap
	}{
		{"port-block", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}}},
		{"stop-relay", "robustness", []netemTap{{Tap: "lm-ua-2", UA: "ua-b", Src: relay, Dst: ua2, Port: 4000}, {Tap: "lm-ua-1", UA: "ua-a", Src: relay, Dst: ua1, Port: 4000}}},
		{"port-block", "baseline", nil},
		{"stop-relay", "check", nil},
	} {
		it := &Item{Item: baseline.Item{CaseID: "M20", Variant: tc.variant, Query: true}, Purpose: runjson.Purpose(tc.purpose)}
		su, err := setupOf(it, topology.G0b(), testCall)
		if err != nil || !reflect.DeepEqual(su.netem, tc.want) {
			t.Errorf("%s %s: netem %+v, %v; want %+v", tc.variant, tc.purpose, su.netem, err, tc.want)
		}
	}
	if _, err := setupOf(&Item{Item: baseline.Item{CaseID: "M01"}, Purpose: "robustness"}, topology.G0b(), testCall); err == nil {
		t.Errorf("a robustness run of M01 has no error")
	}
}

// tcLab answers the netem commands on the fake lab host as on the lab: a
// tap shows libvirt's noqueue root, or its root in other, which tc qdisc
// add does not replace, until an htb root replaces it and after noqueue
// replaces that; tc qdisc del leaves the host's default, fq_codel. fail
// makes the command it names fail, and stuck keeps the htb root.
type tcLab struct {
	attached map[string]bool
	other    map[string]string
	fail     string
	stuck    bool
	drops    int
}

func newTCLab(t *testing.T) (*tcLab, *labFake) {
	l := &tcLab{attached: map[string]bool{}, other: map[string]string{}}
	f := newLabFake(t)
	f.answer = l.answer
	return l, f
}

func (l *tcLab) answer(where string, argv []string) (string, error, bool) {
	cmd := strings.Join(argv, " ")
	if where != "" || !strings.HasPrefix(cmd, "sudo -n -- tc ") {
		return "", nil, false
	}
	if cmd == l.fail {
		return "", errors.New("RTNETLINK answers: Invalid argument"), true
	}
	tap := argv[slices.Index(argv, "dev")+1]
	switch {
	case strings.Contains(cmd, " qdisc show ") && l.attached[tap]:
		return fmt.Sprintf(`[{"kind":"htb","handle":"1:","root":true},{"kind":"netem","handle":"20:","parent":"1:2","drops":%d}]`, l.drops), nil, true
	case strings.Contains(cmd, " qdisc show ") && l.other[tap] != "":
		return `[{"kind":"` + l.other[tap] + `","handle":"0:","root":true}]`, nil, true
	case strings.Contains(cmd, " qdisc show "):
		return `[{"kind":"noqueue","handle":"911e:","root":true}]`, nil, true
	case strings.Contains(cmd, " filter show "):
		return `[]`, nil, true
	case strings.Contains(cmd, " qdisc add dev "+tap+" root "):
		return "", errors.New("Error: NLM_F_REPLACE needed to override."), true
	case strings.HasSuffix(cmd, " replace dev "+tap+" root handle 1: htb"):
		l.attached[tap] = true
	case strings.HasSuffix(cmd, " replace dev "+tap+" root handle 0: noqueue"):
		l.attached[tap] = l.stuck
		delete(l.other, tap)
	case strings.HasSuffix(cmd, " del dev "+tap+" root"):
		l.attached[tap], l.other[tap] = l.stuck, "fq_codel"
	}
	return "", nil, true
}

func stopRelayTaps(t *testing.T) []netemTap {
	su, err := setupOf(&Item{Item: baseline.Item{CaseID: "M20", Variant: "stop-relay"}, Purpose: "robustness"}, topology.G0b(), testCall)
	if err != nil {
		t.Fatal(err)
	}
	return su.netem
}

func TestNetemStartStop(t *testing.T) {
	l, f := newTCLab(t)
	d, dir := testDeps(t, f), t.TempDir()
	taps := stopRelayTaps(t)
	n, why, err := startNetem(t.Context(), d, dir, taps, lab.DefaultNetem)
	if err != nil || len(why) > 0 || n == nil {
		t.Fatalf("startNetem = %v, %q, %v", n, why, err)
	}
	var want []string
	for _, tp := range taps {
		for _, c := range lab.NetemAdd(tp.Tap, tp.Src, tp.Dst, tp.Port, lab.DefaultNetem) {
			want = append(want, ": sudo -n -- "+strings.Join(c, " "))
		}
	}
	got := slices.DeleteFunc(f.called("sudo -n -- tc "), func(c string) bool { return strings.Contains(c, " show ") })
	if !slices.Equal(got, want) {
		t.Errorf("tc changes\n%q\nwant\n%q", got, want)
	}
	if err := n.Stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("Stop = %v, attached %v", err, l.attached)
	}
	var reads []tcRead
	b, err := os.ReadFile(filepath.Join(dir, tcQdiscFile))
	if err == nil {
		err = json.Unmarshal(b, &reads)
	}
	var stages []string
	for _, r := range reads {
		stages = append(stages, r.Stage+" "+r.Tap)
		if r.Error != "" || len(r.Qdisc) == 0 || len(r.Filter) == 0 {
			t.Errorf("read %+v", r)
		}
	}
	wantStages := []string{"before lm-ua-2", "before lm-ua-1", "attached lm-ua-2", "attached lm-ua-1",
		"after-run lm-ua-2", "after-run lm-ua-1", "removed lm-ua-2", "removed lm-ua-1"}
	if err != nil || !slices.Equal(stages, wantStages) {
		t.Errorf("tc-qdisc.json stages %q, %v; want %q", stages, err, wantStages)
	}
}

// Stop reads a tap until netem holds nothing and its count stays the same,
// and records when: a time between the last two reads. A tap that stays busy
// gets its last read, with such a time too.
func TestNetemStopSettles(t *testing.T) {
	counts := func(packets, qlen int) string {
		return fmt.Sprintf(`[{"kind":"htb","root":true},{"kind":"netem","packets":%d,"qlen":%d}]`, packets, qlen)
	}
	var rising []string
	for i := range settleTries + 5 {
		rising = append(rising, counts(100+i, 0))
	}
	for _, tc := range []struct {
		name    string
		reads   []string // the last one again and again
		packets int64
		n       int // how many reads
	}{
		{"quiet", []string{counts(100, 0)}, 100, 2},
		{"two held", []string{counts(100, 2), counts(100, 2), counts(102, 0)}, 102, 4},
		{"one entered between two reads", []string{counts(100, 0), counts(100, 1), counts(101, 0)}, 101, 4},
		{"held to the end", []string{counts(100, 1)}, 100, settleTries + 1},
		{"sent between all reads", rising, 100 + settleTries, settleTries + 1},
	} {
		l, f := newTCLab(t)
		dir := t.TempDir()
		n, _, err := startNetem(t.Context(), testDeps(t, f), dir, stopRelayTaps(t)[:1], lab.DefaultNetem)
		if err != nil {
			t.Fatal(err)
		}
		left := tc.reads
		var at []time.Time // of the reads
		f.answer = func(where string, argv []string) (string, error, bool) {
			if l.attached["lm-ua-2"] && strings.HasSuffix(strings.Join(argv, " "), " qdisc show dev lm-ua-2") {
				out := left[0]
				left = left[min(1, len(left)-1):]
				at = append(at, time.Now())
				return out, nil, true
			}
			return l.answer(where, argv)
		}
		if err := n.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		var reads []tcRead
		if err := readJSON(filepath.Join(dir, tcQdiscFile), &reads); err != nil {
			t.Fatal(err)
		}
		r := reads[slices.IndexFunc(reads, func(r tcRead) bool { return r.Stage == "after-run" })]
		if st, err := netemStats(r.Qdisc); err != nil || st.Packets != tc.packets || len(at) != tc.n {
			t.Errorf("%s: %d reads, the last %+v, %v; want %d and %d packets", tc.name, len(at), st, err, tc.n, tc.packets)
		} else if r.At.Before(at[tc.n-2]) || r.At.After(at[tc.n-1]) {
			t.Errorf("%s: At %v, want it between the last two reads, %v and %v", tc.name, r.At, at[tc.n-2], at[tc.n-1])
		}
	}
}

// Two UAs of one VM share its tap's netem, each by a filter of its own, and
// Stop removes it once.
func TestNetemSharedTap(t *testing.T) {
	l, f := newTCLab(t)
	taps, err := receiverTaps(topology.G0b(), testCall, []string{"ua-b", "ua-d"}, true)
	if err != nil {
		t.Fatal(err)
	}
	n, why, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), taps, lab.DefaultNetem)
	if err != nil || len(why) > 0 {
		t.Fatalf("startNetem = %q, %v", why, err)
	}
	if err := n.Stop(t.Context()); err != nil || l.attached["lm-ua-2"] {
		t.Errorf("Stop = %v, attached %v", err, l.attached)
	}
	var want []string
	for _, c := range append(lab.NetemAdd("lm-ua-2", netip.Addr{}, taps[0].Dst, 4000, lab.DefaultNetem),
		lab.NetemAdd("lm-ua-2", netip.Addr{}, taps[1].Dst, 4000, lab.DefaultNetem)[3], lab.NetemDel("lm-ua-2")) {
		want = append(want, ": sudo -n -- "+strings.Join(c, " "))
	}
	got := slices.DeleteFunc(f.called("sudo -n -- tc "), func(c string) bool { return strings.Contains(c, " show ") })
	if !slices.Equal(got, want) {
		t.Errorf("tc changes\n%q\nwant\n%q", got, want)
	}
	if got := tapNames(taps); !slices.Equal(got, []string{"lm-ua-2"}) {
		t.Errorf("tapNames = %q, want lm-ua-2 once", got)
	}
	var udps []capture.UDP
	for _, dst := range []string{"10.77.0.22:4000", "10.77.0.24:4001", "10.77.0.24:5060", "10.77.0.21:4000"} {
		udps = append(udps, capture.UDP{Src: netip.MustParseAddrPort("10.77.0.12:20000"), Dst: netip.MustParseAddrPort(dst)})
	}
	if got := delayed(udps, taps, "lm-ua-2"); got != 2 {
		t.Errorf("delayed = %d, want the RTP to ua-b and the RTCP to ua-d", got)
	}
	if got := delayed(udps, taps, "lm-ua-1"); got != 0 {
		t.Errorf("delayed = %d on a tap without netem, want 0", got)
	}
}

// A ua tap with an htb root left over keeps every run from starting.
func TestNetemLeftover(t *testing.T) {
	l, f := newTCLab(t)
	l.attached["lm-ua-1"], l.other = true, map[string]string{"lm-ua-2": "fq_codel"}
	n, why, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), nil, lab.DefaultNetem)
	want := []string{"precondition/netem: lm-ua-1 has a htb root qdisc, not noqueue", "precondition/netem: lm-ua-2 has a fq_codel root qdisc, not noqueue"}
	if err != nil || n != nil || !slices.Equal(why, want) {
		t.Errorf("startNetem = %v, %q, %v; want %q", n, why, err, want)
	}
	if got := f.called(" root handle 1: htb"); len(got) > 0 {
		t.Errorf("added %q", got)
	}
}

// A run that fails part way removes what it put on, and Stop fails when a
// root stays.
func TestNetemFails(t *testing.T) {
	l, f := newTCLab(t)
	taps := stopRelayTaps(t)
	l.fail = "sudo -n -- " + strings.Join(lab.NetemAdd(taps[1].Tap, taps[1].Src, taps[1].Dst, taps[1].Port, lab.DefaultNetem)[2], " ")
	n, _, err := startNetem(t.Context(), testDeps(t, f), t.TempDir(), taps, lab.DefaultNetem)
	if err == nil || n == nil || len(n.taps) != 2 {
		t.Fatalf("startNetem = %+v, %v; want both taps to remove and an error", n, err)
	}
	if err := n.Stop(t.Context()); err != nil || l.attached["lm-ua-1"] || l.attached["lm-ua-2"] {
		t.Errorf("Stop = %v, attached %v", err, l.attached)
	}
	l, f = newTCLab(t)
	l.stuck = true
	n, _, err = startNetem(t.Context(), testDeps(t, f), t.TempDir(), taps[:1], lab.DefaultNetem)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Stop(t.Context()); err == nil || !strings.Contains(err.Error(), "lm-ua-2 still has a htb root qdisc") {
		t.Errorf("Stop of a stuck root = %v", err)
	}
	// A failed read still gives a run with taps a netem, with none on,
	// which keeps its records.
	l, f = newTCLab(t)
	l.fail = "sudo -n -- tc -s -j qdisc show dev lm-ua-1"
	dir := t.TempDir()
	if n, _, err = startNetem(t.Context(), testDeps(t, f), dir, taps, lab.DefaultNetem); err == nil || n == nil || len(n.taps) != 0 {
		t.Fatalf("startNetem after a failed read = %+v, %v", n, err)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, tcQdiscFile)); err != nil || string(b) != "[]\n" {
		t.Errorf("tc-qdisc.json %q, %v; want no reads", b, err)
	}
}

// calibrationLab is a lab whose injector on worker-a sends 250 datagrams
// a stream from an unconnected socket, and stops at the second from a
// connected one, as nothing listens; and whose taps saw them, for the UAs'
// RTP port and lab.SecondRTPPort: each probe delayed by delay(tap, i) and
// each control by 50 µs.
func calibrationLab(t *testing.T, delay func(tap string, i int) time.Duration) (*tcLab, *labFake) {
	fakeSudo(t, "", 0)
	oldPush, oldRead := pushTool, readCapture
	t.Cleanup(func() { pushTool, readCapture = oldPush, oldRead })
	pushTool = func(_ context.Context, _ Deps, _ string, vm lab.VM, name, _ string) error {
		if vm.Name != "worker-a" || name != "injector" {
			t.Errorf("pushed %s to %s", name, vm.Name)
		}
		return nil
	}
	l, f := newTCLab(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		switch {
		case where == "worker-a" && len(argv) > 1 && argv[1] == "foreign" && slices.Contains(argv, "-unconnected"):
			return strings.Repeat("sent 1 160 1765000000000000000\n", 250), nil, true
		case where == "worker-a" && len(argv) > 1 && argv[1] == "foreign":
			return "sent 1 160 1765000000000000000\n", errors.New("write udp 10.77.0.11:40000->10.77.0.22:4000: write: connection refused"), true
		}
		return l.answer(where, argv)
	}
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	udps := map[string][]capture.UDP{}
	for _, tp := range stopRelayTaps(t) {
		for i := range 250 {
			b := make([]byte, 172)
			b[0] = 0x80
			binary.BigEndian.PutUint16(b[2:], uint16(i))
			at := t0.Add(time.Duration(i) * 20 * time.Millisecond)
			for _, port := range []uint16{tp.Port, tp.Port + 2, lab.SecondRTPPort, lab.SecondRTPPort + 2} {
				u := capture.UDP{At: at, Src: netip.AddrPortFrom(tp.Src, 40000), Dst: netip.AddrPortFrom(tp.Dst, port), Payload: b}
				udps["lm-worker-a"] = append(udps["lm-worker-a"], u)
				u.At = at.Add(50 * time.Microsecond)
				if port == tp.Port || port == lab.SecondRTPPort {
					u.At = at.Add(delay(tp.Tap, i))
				}
				udps[tp.Tap] = append(udps[tp.Tap], u)
			}
		}
	}
	readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
		return udps[strings.TrimSuffix(filepath.Base(p), ".pcap")], capture.Stats{}, nil
	}
	return l, f
}

func TestNetemCalibrate(t *testing.T) {
	even := func(_ string, i int) time.Duration {
		return 10*time.Millisecond + time.Duration(280*(float64(i)+0.5)/250*1e6)
	}
	_, f := calibrationLab(t, even)
	dir, d := t.TempDir(), testDeps(t, f)
	var slept []time.Duration
	sleep := d.Sleep
	d.Sleep = func(ctx context.Context, dur time.Duration) error {
		slept = append(slept, dur)
		return sleep(ctx, dur)
	}
	n, _, err := startNetem(t.Context(), d, dir, stopRelayTaps(t), lab.DefaultNetem)
	if err != nil {
		t.Fatal(err)
	}
	why, err := n.calibrate(t.Context(), "20261214T000000Z-a1b2")
	if !slices.Equal(slept, []time.Duration{lab.CaptureTail}) {
		t.Errorf("calibrate waited %v before it stopped the captures, want %v", slept, lab.CaptureTail)
	}
	var c netemCalibration
	b, rerr := os.ReadFile(filepath.Join(dir, netemCalibrationFile))
	if rerr == nil {
		rerr = json.Unmarshal(b, &c)
	}
	if err != nil || rerr != nil || len(why) > 0 || !c.Accepted || len(c.Taps) != 2 || c.Taps[1].Probe.Seen != 250 || c.Taps[1].Control.Sent != 250 {
		t.Errorf("calibrate = %q, %v; calibration.json %+v, %v", why, err, c, rerr)
	}
	if got := f.called("worker-a: rm -rf -- /"); len(got) != 1 {
		t.Errorf("the injector's removal %q", got)
	}

	// Without jitter on lm-ua-1, and with drops.
	l, f := calibrationLab(t, func(tap string, i int) time.Duration {
		if tap == "lm-ua-1" {
			return 150 * time.Millisecond
		}
		return even(tap, i)
	})
	l.drops = 2
	n, _, err = startNetem(t.Context(), testDeps(t, f), t.TempDir(), stopRelayTaps(t), lab.DefaultNetem)
	if err != nil {
		t.Fatal(err)
	}
	why, err = n.calibrate(t.Context(), "20261214T000000Z-a1b2")
	want := []string{"precondition/netem: lm-ua-2 netem dropped 2 datagrams",
		"precondition/netem: lm-ua-1 10.77.0.21:4000: delays 0.500 from uniform in 10 to 290 ms, over 0.123",
		"precondition/netem: lm-ua-1 netem dropped 2 datagrams"}
	if err != nil || !slices.Equal(why, want) {
		t.Errorf("calibrate = %v\n%q\nwant\n%q", err, why, want)
	}

	// An injector that fails leaves the error in calibration.json.
	l.attached, dir = map[string]bool{}, t.TempDir()
	f.answer = func(where string, argv []string) (string, error, bool) {
		if where == "worker-a" {
			return "", errors.New("no route"), true
		}
		return l.answer(where, argv)
	}
	n, _, _ = startNetem(t.Context(), testDeps(t, f), dir, stopRelayTaps(t), lab.DefaultNetem)
	_, err = n.calibrate(t.Context(), "20261214T000000Z-a1b2")
	b, rerr = os.ReadFile(filepath.Join(dir, netemCalibrationFile))
	if err == nil || rerr != nil || !strings.Contains(string(b), "no route") || !strings.Contains(string(b), `"accepted": false`) {
		t.Errorf("calibrate = %v; calibration.json %s, %v", err, b, rerr)
	}
}

// The tap of a UA behind a NAT that rewrites its ports has a filter for each
// relay, and the calibration names them.
func TestNetemRelayFilters(t *testing.T) {
	_, f := calibrationLab(t, func(_ string, i int) time.Duration {
		return 10*time.Millisecond + time.Duration(280*(float64(i)+0.5)/250*1e6)
	})
	tp := netemTap{Tap: "lm-ua-1", UA: "ua-a", Src: netip.MustParseAddr("10.77.0.11"), Dst: netip.MustParseAddr("10.77.0.21"), Port: nat.RewriteMin}
	var want []string
	for _, ip := range []string{"10.77.0.11", "10.77.0.12"} {
		tp.Relays = append(tp.Relays, netip.MustParseAddr(ip))
		want = append(want, strings.Join(lab.NetemFilter(tp.Tap, netip.MustParseAddr(ip), tp.Dst, tp.Port, tp.mask()), " "))
	}
	dir := t.TempDir()
	n, _, err := startNetem(t.Context(), testDeps(t, f), dir, []netemTap{tp}, lab.DefaultNetem)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range want {
		if len(f.called(": sudo -n -- "+w)) != 1 {
			t.Errorf("%q was not run once: %q", w, f.called("sudo -n -- tc filter"))
		}
	}
	if _, err := n.calibrate(t.Context(), "20261214T000000Z-a1b2"); err != nil {
		t.Fatal(err)
	}
	var c netemCalibration
	b, err := os.ReadFile(filepath.Join(dir, netemCalibrationFile))
	if err := errors.Join(err, json.Unmarshal(b, &c)); err != nil || len(c.Taps) != 1 || c.Taps[0].Filter != strings.Join(want, "; ") {
		t.Errorf("calibration.json has %+v, %v; want the filters %q", c.Taps, err, want)
	}
}

// A robustness run whose netem failed before its calibration keeps both
// records, the error in calibration.json.
func TestNetemRecordsOnFailure(t *testing.T) {
	l, f := newTCLab(t)
	l.fail = "sudo -n -- tc -s -j qdisc show dev lm-ua-1"
	rc := RunContext{RunID: "20261214T000000Z-a1b2", Dir: t.TempDir()}
	n, _, err := labOps{testDeps(t, f)}.startNetem(t.Context(), rc, stopRelayTaps(t))
	if err == nil || n == nil {
		t.Fatalf("startNetem = %v, %v; want an error and a netem to stop", n, err)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	var c netemCalibration
	b, err := os.ReadFile(filepath.Join(rc.Dir, netemCalibrationFile))
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	_, qerr := os.Stat(filepath.Join(rc.Dir, tcQdiscFile))
	if err != nil || qerr != nil || c.Accepted || !strings.Contains(c.Error, "RTNETLINK answers") {
		t.Errorf("calibration.json %+v, %v; tc-qdisc.json %v", c, err, qerr)
	}
}

func TestNetemDelays(t *testing.T) {
	dir := t.TempDir()
	if got, err := netemDelays(dir); got != nil || err != nil {
		t.Errorf("without a calibration: %v, %v", got, err)
	}
	writeFile(t, filepath.Join(dir, netemCalibrationFile), `{"delayMs":150,"jitterMs":140,"taps":[{"tap":"lm-ua-2","ua":"ua-b"},{"tap":"lm-ua-1","ua":"ua-a"}]}`)
	got, err := netemDelays(dir)
	if want := map[string]time.Duration{"ua-a": 290 * time.Millisecond, "ua-b": 290 * time.Millisecond}; err != nil || !maps.Equal(got, want) {
		t.Errorf("delays %v, %v; want %v", got, err, want)
	}
}

// A robustness run counts when its netem held and delayed exactly the
// relay's media to the UA during the run.
func TestNetemChecks(t *testing.T) {
	old := readCapture
	t.Cleanup(func() { readCapture = old })
	relay, ua := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.22")
	var udps []capture.UDP
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for i := range 1000 {
		udps = append(udps, capture.UDP{At: t0.Add(time.Duration(i) * time.Second), Src: netip.AddrPortFrom(relay, 20000), Dst: netip.AddrPortFrom(ua, 4000+uint16(i%2))})
	}
	udps = append(udps, capture.UDP{Src: netip.AddrPortFrom(relay, 20000), Dst: netip.AddrPortFrom(ua, 5060)},
		capture.UDP{Src: netip.MustParseAddrPort("10.77.0.12:20000"), Dst: netip.AddrPortFrom(ua, 4000)})
	readCapture = func(p string) ([]capture.UDP, capture.Stats, error) {
		if filepath.Base(p) != "tap-lm-ua-2.pcap" {
			return nil, capture.Stats{}, errors.New("no such capture")
		}
		if filepath.Base(filepath.Dir(p)) != "capture" {
			return udps[:80], capture.Stats{}, nil
		}
		return udps, capture.Stats{}, nil
	}
	cal := `{"delayMs":150,"jitterMs":70,"taps":[{"tap":"lm-ua-2","ua":"ua-b"}],"accepted":true}`
	qdisc := func(n, drops int) string {
		return fmt.Sprintf(`[{"kind":"htb"},{"kind":"netem",%s,"packets":%d,"drops":%d,"qlen":0}]`, formalOptions, n, drops)
	}
	reads := func(end, drops int) string {
		b, _ := json.Marshal([]tcRead{{Stage: "calibrated", Tap: "lm-ua-2", Qdisc: qdisc(250, 0)}, {Stage: "after-run", Tap: "lm-ua-2", Qdisc: qdisc(end, drops)}})
		return string(b)
	}
	// All but the last datagram were on the tap by the read after the run.
	timed := func(end int) string {
		return strings.Replace(reads(end, 0), `"after-run",`, `"after-run","at":"2026-12-07T12:16:38.5Z",`, 1)
	}
	r := runjson.Run{CaseID: "M20", Variant: "port-block", Purpose: "robustness", Injections: []runjson.Injection{{ID: "block", Kind: "port-block"}},
		Directions: []runjson.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}, {CallID: "c1", From: "ua-b", To: "ua-a"}}}
	for _, tc := range []struct {
		name, cal, reads, why string
	}{
		{"held", cal, reads(1250, 0), ""},
		{"one more", cal, reads(1251, 0), "lm-ua-2: netem sent 1001 datagrams after the calibration, dropped 0 and held 0, and the run's captures of the tap have 1000"},
		{"one captured after the read", cal, timed(1249), ""},
		{"one captured after the read, one lost", cal, timed(1250), "lm-ua-2: netem sent 1000 datagrams after the calibration, dropped 0 and held 0, and the run's captures of the tap have 999"},
		{"dropped", cal, reads(1250, 1), "dropped 1"},
		{"tc's netem is another", strings.Replace(cal, "70", "140", 1), reads(1250, 0), "tc printed netem {DelayMs:150 JitterMs:70} after the calibration and {DelayMs:150 JitterMs:70} after the run, want {DelayMs:150 JitterMs:140}"},
		{"not held", strings.Replace(cal, "true", "false", 1), reads(1250, 0), "the calibration did not hold"},
		{"other UA", strings.Replace(cal, `"ua-b"`, `"ua-a"`, 1), reads(1250, 0), `netem delayed the media to ["ua-a"], but the run's injections cut the directions to ["ua-b"]`},
		{"both UAs", strings.Replace(cal, `}]`, `},{"tap":"lm-ua-1","ua":"ua-a"}]`, 1), reads(1250, 0), `netem delayed the media to ["ua-a" "ua-b"]`},
		{"no reads", cal, "[]", "lm-ua-2: no calibrated read; no after-run read"},
		{"no record", cal, "", "execution/netem: open ./lab/netem/tc-qdisc.json: no such file"},
		{"two tries set aside", cal, reads(1410, 0), ""},
		{"two tries set aside, one more", cal, reads(1411, 0), "netem sent 1161 datagrams after the calibration, dropped 0 and held 0, and the run's captures of the tap have 1160"},
	} {
		dir := t.TempDir()
		if strings.HasPrefix(tc.name, "two tries") {
			writeFile(t, filepath.Join(dir, "capture-1", "tap-lm-ua-2.pcap"), "")
			writeFile(t, filepath.Join(dir, "capture-2", "tap-lm-ua-2.pcap"), "")
		}
		writeFile(t, filepath.Join(dir, "call.json"), `{"caller":"ua-a","callee":"ua-b","duration":"20s"}`)
		writeFile(t, filepath.Join(dir, netemCalibrationFile), tc.cal)
		if tc.reads != "" {
			writeFile(t, filepath.Join(dir, tcQdiscFile), tc.reads)
		}
		got := fmt.Sprint(netemChecks(dir, r))
		if tc.why == "" && got != "[]" || tc.why != "" && !strings.Contains(got, "execution/netem: ") || !strings.Contains(got, tc.why) {
			t.Errorf("%s: %s, want %q", tc.name, got, tc.why)
		}
	}
}

// A formal run of M15-P2, M19 or NG15 needs the netem of the formal runs.
func TestNetemChecksM15P2(t *testing.T) {
	for _, tc := range []struct {
		caseID, variant string
		delay, jitter   int
		why             string
	}{
		{"M15-P2", "update", 150, 70, ""},
		{"M15-P2", "update", 1, 0, "execution/netem: 1 ms with 0 ms of jitter, want 150 ms with 70 ms"},
		{"M15-P2", "update", 100, 70, "execution/netem: 100 ms with 70 ms of jitter, want 150 ms with 70 ms"},
		{"M15-P2", "update", 150, 20, "execution/netem: 150 ms with 20 ms of jitter, want 150 ms with 70 ms"},
		{"M19", "dtls", 150, 70, ""},
		{"M19", "dtls", 20, 0, "execution/netem: 20 ms with 0 ms of jitter, want 150 ms with 70 ms"},
		{"NG15", "dtls", 20, 0, "execution/netem: 20 ms with 0 ms of jitter, want 150 ms with 70 ms"},
		{"M01", "", 150, 20, ""},
	} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "call.json"), `{"caller":"ua-a","callee":"ua-b","duration":"11m0s"}`)
		writeFile(t, filepath.Join(dir, netemCalibrationFile), fmt.Sprintf(`{"delayMs":%d,"jitterMs":%d,"accepted":true}`, tc.delay, tc.jitter))
		writeFile(t, filepath.Join(dir, tcQdiscFile), "[]")
		r := runjson.Run{CaseID: tc.caseID, Variant: runjson.Variant(tc.variant), Purpose: "formal",
			Directions: []runjson.Direction{{CallID: "c1", From: "ua-a", To: "ua-b"}}}
		// The empty reads give each tap a reason of its own.
		got := fmt.Sprint(netemChecks(dir, r))
		if !strings.Contains(got, "no calibrated read") || !strings.Contains(got, tc.why) || strings.Contains(got, "want 150 ms") != (tc.why != "") {
			t.Errorf("%s under %d ms with %d ms: %s, want %q", tc.caseID, tc.delay, tc.jitter, got, tc.why)
		}
	}
}

// A formal run puts its plan's netem, of a judged cell, on both UAs' taps,
// for what any relay sends them.
func TestFormalNetemTaps(t *testing.T) {
	top := topology.G0b()
	top.G2 = true
	formal := func(n *lab.Netem) *Item {
		return &Item{Item: baseline.Item{CaseID: "M01"}, Purpose: "formal", Netem: n}
	}
	su, err := setupOf(formal(&lab.Netem{DelayMs: 150, JitterMs: 70}), top, testCall)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tp := range su.netem {
		got = append(got, tp.UA+" "+strings.Join(tp.filters()[0][12:], " "))
	}
	want := []string{"ua-b match ip dst 10.77.0.22/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2", "ua-a match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"}
	if !slices.Equal(got, want) {
		t.Errorf("formal netem filters\n%q\nwant\n%q", got, want)
	}
	// ua-d answers X01's variant second in ua-b's place.
	x01 := formal(&lab.Netem{DelayMs: 150, JitterMs: 70})
	x01.CaseID, x01.Variant = "X01", "second"
	su, err = setupOf(x01, top, testCall)
	if err != nil || len(su.netem) != 2 || su.netem[0].UA != "ua-d" || su.netem[0].Dst != netip.MustParseAddr("10.77.0.24") {
		t.Errorf("X01 second: netem taps %+v, %v; want ua-d's and ua-a's", su.netem, err)
	}
	// M10's second call has its netem beside the first one's.
	m10 := formal(&lab.Netem{DelayMs: 150, JitterMs: 70})
	m10.CaseID, m10.Variant = "M10", "planned"
	if su, err = setupOf(m10, top, testCall); err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, tp := range su.netem {
		got = append(got, tp.UA+" "+tp.Tap+" "+tp.Dst.String())
	}
	if want := []string{"ua-b lm-ua-2 10.77.0.22", "ua-a lm-ua-1 10.77.0.21", "ua-d lm-ua-2 10.77.0.24", "ua-c lm-ua-1 10.77.0.23"}; !slices.Equal(got, want) {
		t.Errorf("M10: netem taps %q, want %q", got, want)
	}
	for _, n := range []*lab.Netem{nil, &lab.DefaultNetem} {
		if _, err := setupOf(formal(n), top, testCall); err == nil {
			t.Errorf("netem %+v: a formal run took it", n)
		}
	}
}

// Behind N02's NAT ua-a gets RTP and SIP at the NAT's ports, and its netem
// delays only what a relay sends there.
func TestFormalNetemTapsNAT(t *testing.T) {
	top := topology.G0b()
	top.G2 = true
	const filter = "match ip src 10.77.0.%d/32 match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 40000 0xc000 flowid 1:2"
	for _, tc := range []struct {
		caseID, variant string
		filters         []string
		port            uint16 // the relay sends ua-a's RTP to
		control         uint16
	}{
		{"N01", "preserve", []string{"match ip dst 10.77.0.21/32 match ip protocol 17 0xff match ip dport 4000 0xfffe flowid 1:2"}, 4000, 4002},
		{"N02", "rewrite", []string{fmt.Sprintf(filter, 11), fmt.Sprintf(filter, 12)}, 40999, 49152},
		{"N02", "return-dropped", []string{fmt.Sprintf(filter, 11), fmt.Sprintf(filter, 12)}, 40999, 49152},
	} {
		it := &Item{Item: baseline.Item{CaseID: tc.caseID, Variant: tc.variant}, Purpose: "formal", Netem: &lab.Netem{DelayMs: 150, JitterMs: 70}}
		su, err := setupOf(it, top, testCall)
		if err != nil || len(su.netem) != 2 || su.netem[0].Relays != nil {
			t.Fatalf("%s %s: netem taps %+v, %v; want ua-b's of any source and ua-a's", tc.caseID, tc.variant, su.netem, err)
		}
		tp := su.netem[1]
		var got []string
		for _, f := range tp.filters() {
			got = append(got, strings.Join(f[12:], " "))
		}
		if !slices.Equal(got, tc.filters) || tp.control() != tc.control {
			t.Errorf("%s %s: filters %q, control port %d; want %q, %d", tc.caseID, tc.variant, got, tp.control(), tc.filters, tc.control)
		}
		for _, d := range []struct {
			src  string
			port uint16
			want bool
		}{{"10.77.0.11:30000", tc.port, true}, {"10.77.0.12:30000", tc.port, true}, {"10.77.0.11:30000", tc.control, false}, {"10.77.0.10:5060", 40500, false}} {
			u := capture.UDP{Src: netip.MustParseAddrPort(d.src), Dst: netip.AddrPortFrom(tp.Dst, d.port)}
			if got := tp.delays(u); got != d.want {
				t.Errorf("%s %s: from %s to port %d delayed %t, want %t", tc.caseID, tc.variant, d.src, d.port, got, d.want)
			}
		}
	}
}

// A formal G2 run records the netem it measured under, which run.json
// requires of a lab media run.
func TestEvidenceFormalNetem(t *testing.T) {
	nm := lab.Netem{DelayMs: 150, JitterMs: 70}
	_, f := calibrationLab(t, func(_ string, i int) time.Duration {
		return 80*time.Millisecond + time.Duration(140*(float64(i)+0.5)/250*1e6)
	})
	s, d, rc := evidenceRun(t)
	s.Item = &Item{Item: baseline.Item{CaseID: "M01", Declared: "pass"}, Purpose: "formal", Series: 1, Attempt: 1,
		PlanSHA256: strings.Repeat("a", 64), OracleSHA256: strings.Repeat("b", 64), Netem: &nm}
	s.CallEnd = s.End.Add(-10 * time.Second)
	var calls []string
	fakeBridgeCalls(t, &calls)
	netemRule := regexp.MustCompile(`(?m)^lab(\.netemCalibration|\.tcQdisc)?:`)
	// evidenceRun lays out every file a run may name; only startNetem
	// writes these.
	for _, name := range []string{netemCalibrationFile, tcQdiscFile} {
		if err := os.Remove(filepath.Join(rc.Dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Without the netem's record Encode refuses the run.
	r, err := Evidence(s, d, rc, evidenceCall)
	if err != nil || !netemRule.MatchString(r.Validate().Error()) {
		t.Fatalf("run without netem: %v; want lab.netemCalibration refused", err)
	}
	su, err := setupOf(s.Item, d.Topology, evidenceCall)
	if err != nil {
		t.Fatal(err)
	}
	n, why, err := startNetem(t.Context(), testDeps(t, f), rc.Dir, su.netem, nm)
	if err != nil || len(why) > 0 || n == nil {
		t.Fatalf("startNetem = %v, %q, %v", n, why, err)
	}
	if why, err := n.calibrate(t.Context(), rc.RunID); err != nil || len(why) > 0 {
		t.Fatalf("calibrate = %q, %v", why, err)
	}
	if err := n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err = Evidence(s, d, rc, evidenceCall); err != nil {
		t.Fatal(err)
	}
	if err := r.Validate(); err != nil && netemRule.MatchString(err.Error()) {
		t.Errorf("formal run's netem record does not validate:\n%v", err)
	}
}
