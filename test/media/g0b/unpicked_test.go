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
	"bytes"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/offline"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/topology"
)

func tapPath(dir, vm string) string { return filepath.Join(dir, "capture", tapID(vm)+".pcap") }

func editTap(t *testing.T, dir, vm string, edit func([]capture.UDP) []capture.UDP) {
	t.Helper()
	udps, _, err := capture.ReadUDP(tapPath(dir, vm))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, tapPath(dir, vm), string(pcapOf(t, edit(udps))))
}

// swapRelays gives relay-1 and relay-2 each other's address in dir, so that
// the recorded call's SDPs name relay-2 and its media are at relay-1's tap.
func swapRelays(t *testing.T, dir string) {
	t.Helper()
	top := topology.G0b()
	top.Relays[0].IP, top.Relays[1].IP = top.Relays[1].IP, top.Relays[0].IP
	if err := lab.WriteRecord(filepath.Join(dir, ownTopologyFile), top); err != nil {
		t.Fatal(err)
	}
}

// stray adds a datagram of ua to the tap of vm.
func stray(t *testing.T, dir, vm, ua string) {
	t.Helper()
	editTap(t, dir, vm, func(udps []capture.UDP) []capture.UDP {
		u, _ := topology.G0b().UA(ua)
		return append(udps, capture.UDP{At: time.Unix(0, 0), Src: netip.AddrPortFrom(u.IP, 4000), Dst: netip.MustParseAddrPort("10.77.0.13:20000"), Payload: []byte("rtp")})
	})
}

// nameRelay puts ip for relay-1's address in the SDPs that Kamailio sent
// to the UA at to.
func nameRelay(t *testing.T, dir, ip string, to netip.Addr) {
	t.Helper()
	editTap(t, dir, "cp", func(udps []capture.UDP) []capture.UDP {
		for i, u := range udps {
			if u.Dst.Addr() == to {
				udps[i].Payload = bytes.ReplaceAll(u.Payload, []byte("10.77.0.11"), []byte(ip))
			}
		}
		return udps
	})
}

// TestUnpickedIdle judges the relays' taps of the recorded M01, whose SDPs
// name relay-1, without Kamailio's pick.
func TestUnpickedIdle(t *testing.T) {
	uas := topology.G0b().UAs
	void := []string{"path-idle-worker-a void", "path-idle-worker-b void"}
	both := []string{"path-idle-worker-a fail", "path-idle-worker-b fail"}
	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		edit func(dir string)
		want []string
	}{
		{"the other tap saw nothing", func(string) {}, void[1:]},
		{"the other tap saw ua-a", func(dir string) { stray(t, dir, "worker-b", "ua-a") }, []string{"path-idle-worker-b fail"}},
		{"the other tap saw ua-b", func(dir string) { stray(t, dir, "worker-b", "ua-b") }, []string{"path-idle-worker-b fail"}},
		{"the SDPs name relay-2, relay-1's tap saw the call", func(dir string) { swapRelays(t, dir) }, []string{"path-idle-worker-a fail"}},
		{"the same with worker-c in worker-a's place", func(dir string) {
			swapRelays(t, dir)
			if err := os.Rename(tapPath(dir, "worker-a"), tapPath(dir, "worker-c")); err != nil {
				t.Fatal(err)
			}
		}, []string{"path-idle-worker-c fail"}},
		{"another call on the other relay", func(dir string) { stray(t, dir, "worker-b", "ua-c") }, void[1:]},
		{"no SIP, the other tap saw nothing", func(dir string) {
			editTap(t, dir, "cp", func([]capture.UDP) []capture.UDP { return nil })
		}, void},
		{"no SIP, another call on the other relay", func(dir string) {
			editTap(t, dir, "cp", func([]capture.UDP) []capture.UDP { return nil })
			stray(t, dir, "worker-b", "ua-c")
		}, void},
		{"no SIP", func(dir string) {
			editTap(t, dir, "cp", func([]capture.UDP) []capture.UDP { return nil })
			stray(t, dir, "worker-b", "ua-a")
		}, both},
		{"SDPs of two relays", func(dir string) {
			nameRelay(t, dir, "10.77.0.12", uas[0].IP)
			stray(t, dir, "worker-b", "ua-a")
		}, both},
		{"SDPs of no relay", func(dir string) {
			nameRelay(t, dir, "10.77.0.13", uas[0].IP)
			nameRelay(t, dir, "10.77.0.13", uas[1].IP)
			stray(t, dir, "worker-b", "ua-a")
		}, both},
		{"picked", func(dir string) {
			stray(t, dir, "worker-b", "ua-a")
			if err := os.Rename(filepath.Join(dir, ownTopologyFile), filepath.Join(dir, topologyFile)); err != nil {
				t.Fatal(err)
			}
		}, nil},
	} {
		_, rc := recordedG2(t, baseline.Item{CaseID: "M01"})
		tc.edit(rc.Dir)
		r := runjson.Run{CaseID: "M01"}
		for _, vm := range runLab(rc.Dir).Names() {
			id := runjson.ID(tapID(vm))
			// Each tap is whole, so only the missing pick voids it.
			_, st, _ := capture.ReadUDP(tapPath(rc.Dir, vm))
			counts := fmt.Sprintf("tcpdump: listening on tap\n%d packets captured\n%[1]d packets received by filter\n0 packets dropped by kernel\n", st.Frames)
			r.Captures = append(r.Captures, runjson.Capture{ID: id, PCAP: id + "-pcap", Stderr: runjson.Text(counts), Stop: runjson.CaptureStop{At: &at}})
			r.CaptureHealth = append(r.CaptureHealth, runjson.CaptureHealth{Capture: id, Ready: runjson.Ready{CallStartAt: at},
				Stop: runjson.StopHealth{IntervalEnd: &at}, Drops: runjson.Drops{OK: true}})
			r.Files = append(r.Files, runjson.File{ID: id + "-pcap", Path: runjson.RelPath("capture/" + tapID(vm) + ".pcap")})
		}
		js, err := idleJudgments(rc.Dir, r)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var got []string
		for _, j := range js {
			got = append(got, fmt.Sprintf("%s %s", j.ID, j.Result))
			if noPick := slices.Equal(j.Reasons, []runjson.Reason{"observation-requirement/input: the relay that Kamailio chose is not known"}); noPick != (j.Result == "void") {
				t.Errorf("%s: %s is %s for %q", tc.name, j.ID, j.Result, j.Reasons)
			}
			if j.Result == "fail" && !strings.Contains(string(j.Reasons[0]), "; the first at ") {
				t.Errorf("%s: %s fails for %q, which has no time", tc.name, j.ID, j.Reasons)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A formal run without Kamailio's pick fails when ua-a's media reached a
// relay that the SDPs do not name, or both relays with no SDP to name one,
// and is INVALID otherwise. M20 is INVALID for each.
func TestJudgeFormalStray(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		m20, swap, noSIP, stray bool
		want                    runjson.VerdictValue
		reason                  string
	}{
		{"SDPs of relay-1", false, false, false, true, "FAIL", "content/path-idle: tap-lm-worker-b saw 1 datagrams of the call's UAs, whose SDPs name relay-1"},
		{"SDPs of relay-2", false, true, false, false, "FAIL", "whose SDPs name relay-2"},
		{"no SIP", false, false, true, true, "FAIL", "content/path-idle: tap-lm-worker-a saw"},
		{"no stray media", false, false, false, false, "INVALID", "the relay that Kamailio chose is not known"},
		{"no SIP, no stray media", false, false, true, false, "INVALID", "the relay that Kamailio chose is not known"},
		{"M20", true, false, false, true, "INVALID", "execution/premise: content/path-idle: tap-lm-worker-b"},
	} {
		_, rc := recordedG2(t, baseline.Item{CaseID: "M01"})
		if tc.stray {
			stray(t, rc.Dir, "worker-b", "ua-a")
		}
		if tc.noSIP {
			editTap(t, rc.Dir, "cp", func([]capture.UDP) []capture.UDP { return nil })
		}
		dir := formalDir(t, "", "{}", 0)
		if err := os.Rename(filepath.Join(dir, topologyFile), filepath.Join(dir, ownTopologyFile)); err != nil {
			t.Fatal(err)
		}
		if tc.swap {
			swapRelays(t, dir)
		}
		r := readRun(t, dir)
		if tc.m20 {
			r.CaseID, r.Variant = "M20", "port-block"
		}
		r.CaptureHealth[0].Expect = ""
		k := slices.IndexFunc(r.Files, func(f runjson.File) bool { return f.ID == r.Captures[0].PCAP })
		for _, vm := range []string{"cp", "worker-a", "worker-b"} {
			tap, h, file := r.Captures[0], r.CaptureHealth[0], r.Files[k]
			tap.ID, tap.Interface = runjson.ID(tapID(vm)), "lm-"+vm
			tap.PCAP, h.Capture = tap.ID+"-pcap", tap.ID
			file.ID, file.Path = tap.PCAP, runjson.RelPath("capture/"+tapID(vm)+".pcap")
			r.Captures, r.CaptureHealth, r.Files = append(r.Captures, tap), append(r.CaptureHealth, h), append(r.Files, file)
			g0a.AddIncomplete(&r, h.Capture)
			b, err := os.ReadFile(tapPath(rc.Dir, vm))
			if err != nil {
				t.Fatal(err)
			}
			writeFile(t, tapPath(dir, vm), string(b))
		}
		writeRun(t, dir, r)
		r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if v := r.Verdict; v.Value != tc.want || !strings.Contains(fmt.Sprint(v.Reasons), tc.reason) {
			t.Errorf("%s: verdict %+v, want %s with %q", tc.name, *v, tc.want, tc.reason)
		}
	}
}

// A formal run whose run.json has no direction is INVALID for that alone.
func TestJudgeFormalNoDirections(t *testing.T) {
	dir := formalDir(t, "", "{}", 0)
	r := readRun(t, dir)
	r.Directions, r.Judgments = nil, nil
	writeRun(t, dir, r)
	rest := analyzeRun
	analyzeRun = func(in offline.Input) (offline.Result, error) {
		res, err := rest(in)
		for i := range res.Seen.Judgments {
			res.Seen.Judgments[i].Direction = judge.Direction{}
		}
		return res, err
	}
	r, err := JudgeFormal(dir, oracle.Params{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := r.Verdict; v.Value != "INVALID" || !strings.Contains(fmt.Sprint(v.Reasons), "run.json has no direction from ua-a to ua-b") {
		t.Errorf("verdict %+v, want INVALID for the directions", *v)
	}
}
