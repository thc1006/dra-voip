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

package g0a

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// TestLateInvite2xxAfterDelete sends Kamailio the callee's INVITE 2xx again
// after the call's BYE, on the G0a topology with the two relays: g0.cfg
// must drop it, so that the relay gets no answer after the delete and the
// caller no 200 after its BYE. The UAs are lateua, by hand-written UDP,
// in containers at ua-a's and ua-b's addresses.
func TestLateInvite2xxAfterDelete(t *testing.T) {
	useProc(t, "/proc")
	if err := CheckMemory(); err != nil {
		t.Fatal(err)
	}
	rt, err := containers.New()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(bin, "lateua"), "./internal/lateua")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	topo := topology.G0a()
	dir := filepath.Join(t.TempDir(), "run")
	d := defaultDeps(rt, TcpdumpFor(rt))
	c := Call{"ua-a", "ua-b", 20 * time.Second}
	ua := func(r *runner, name string, args ...string) containers.Spec {
		u, _ := topo.UA(name)
		return containers.Spec{Name: containerName(topo, name), Image: RTPengineImage, Labels: r.labels, Network: topo.Network,
			IP: u.IP, KeepID: true, Mounts: []containers.Mount{{Host: bin, Container: "/lateua", ReadOnly: true}},
			Args: append([]string{"/lateua/lateua", "-addr", netip.AddrPortFrom(u.IP, topo.SIPPort).String()}, args...)}
	}
	_, err = runWith(t.Context(), d, topology.G0a(), dir, lab.NewRunID(), c, func(ctx context.Context, r *runner) error {
		callee := ua(r, c.Callee, "-role", "callee")
		caller := ua(r, c.Caller, "-role", "caller", "-proxy", netip.AddrPortFrom(topo.Kamailio.IP, topo.SIPPort).String(),
			"-to", "sip:ua-b@10.77.10.22:5060", "-from", c.Caller)
		if err := r.start(ctx, callee, nil); err != nil {
			return err
		}
		time.Sleep(time.Second) //nolint:forbidigo // for the callee to listen
		if err := r.start(ctx, caller, nil); err != nil {
			return err
		}
		for _, n := range []string{caller.Name, callee.Name} {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			code, err := r.rt.Wait(ctx, n)
			cancel()
			if err == nil && code != 0 {
				err = fmt.Errorf("%s exited with %d", n, code)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	klog, _ := os.ReadFile(filepath.Join(dir, "logs", containerName(topo, "kamailio")+".log"))
	logs := func() string {
		var b strings.Builder
		for _, n := range []string{"kamailio", c.Caller, c.Callee} {
			l, _ := os.ReadFile(filepath.Join(dir, "logs", containerName(topo, n)+".log"))
			fmt.Fprintf(&b, "--- %s\n%s", n, l)
		}
		return b.String()
	}
	if err != nil {
		t.Fatalf("run: %v\n%s", err, logs())
	}

	udps, _, err := capture.ReadUDP(filepath.Join(dir, "capture/bridge.pcap"))
	if err != nil {
		t.Fatal(err)
	}
	caller, _ := topo.UA(c.Caller)
	callee, _ := topo.UA(c.Callee)
	kam := netip.AddrPortFrom(topo.Kamailio.IP, topo.SIPPort)
	invite := callerInvite(udps, netip.AddrPortFrom(caller.IP, topo.SIPPort), kam)
	if invite == nil {
		t.Fatalf("no INVITE from the caller\n%s", logs())
	}
	callID := invite.m.CallID
	if !strings.Contains(string(klog), "G0-FAIL answer after delete ci="+callID) {
		t.Errorf("Kamailio did not log the dropped 2xx of %s\n%s", callID, logs())
	}
	// By time, not by counts: nothing of the call after the delete or BYE.
	var deleted, bye time.Time
	lateOK := 0
	for _, u := range udps {
		if relay := slices.IndexFunc(topo.Relays, func(r topology.Relay) bool { return u.Dst == netip.AddrPortFrom(r.IP, r.NGPort) }); relay >= 0 && u.Src.Addr() == kam.Addr() {
			m, err := parseNG(u.Payload)
			if err != nil || m.dict["call-id"] != callID {
				continue
			}
			switch cmd := m.dict["command"]; {
			case cmd == "delete" && deleted.IsZero():
				deleted = u.At
			case cmd == "answer" && !deleted.IsZero():
				t.Errorf("Kamailio sent an answer at %v, after the delete at %v", u.At, deleted)
			}
			continue
		}
		m, err := sipmsg.Parse(u.Payload)
		if err != nil || m.CallID != callID {
			continue
		}
		switch {
		case m.IsRequest && m.Method == "BYE" && u.Src.Addr() == caller.IP && bye.IsZero():
			bye = u.At
		case !m.IsRequest && m.CSeqMethod == "INVITE" && m.Status == 200 && u.Src.Addr() == callee.IP && !bye.IsZero():
			lateOK++
		case !m.IsRequest && m.CSeqMethod == "INVITE" && m.Status == 200 && u.Dst.Addr() == caller.IP && !bye.IsZero():
			t.Errorf("Kamailio sent the caller a 200 for the INVITE at %v, after its BYE at %v", u.At, bye)
		}
	}
	if deleted.IsZero() || bye.IsZero() || lateOK != 1 {
		t.Errorf("delete at %v, BYE at %v, %d late 2xx from the callee; want both and one\n%s", deleted, bye, lateOK, logs())
	}
}
