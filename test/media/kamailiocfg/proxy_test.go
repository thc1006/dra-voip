//go:build g0a && linux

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
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/containers/containertest"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/kamailiocfg"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/sipua"
	"github.com/thc1006/dra-voip/test/media/tone"
)

// startLabProxy starts the lab's proxy.cfg with 127.0.0.3 as its address
// inside the NAT, which it returns, and 127.0.0.2, proxyList's, outside.
func (k *g2) startLabProxy() netip.AddrPort {
	k.t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "e2e", "g3", "proxy.cfg"))
	if err != nil {
		k.t.Fatal(err)
	}
	inside := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.3"), freePort(k.t))
	cfg := strings.NewReplacer("10.77.1.2:5060", inside.String(), "10.77.0.21:5060", fmt.Sprintf("127.0.0.2:%d", freePort(k.t)),
		`"10.77.0.10", "5060"`, fmt.Sprintf(`"%s", "%d"`, k.sip.Addr(), k.sip.Port())).Replace(string(b))
	dir := k.t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proxy.cfg"), []byte(cfg), 0o644); err != nil {
		k.t.Fatal(err)
	}
	name := k.name + "-proxy"
	k.t.Cleanup(func() { containertest.Remove(k.t, k.rt, name) })
	if err := k.rt.Start(k.t.Context(), containers.Spec{Name: name, Image: kamailiocfg.Image, Labels: map[string]string{"io.dravoip.tool": "g2cfg-test"},
		HostNetwork: true, FollowLogs: true, Mounts: []containers.Mount{{Host: dir, Container: "/cfg", ReadOnly: true}}, Args: []string{"-f", "/cfg/proxy.cfg", "-M", "16"}}); err != nil {
		k.t.Fatal(err)
	}
	return inside
}

// scripted runs the call of two sipua UAs, the caller behind the proxy at
// via, with their steps, and returns its Call-ID.
func (k *g2) scripted(via netip.AddrPort, caller, callee string) string {
	k.t.Helper()
	addr := func(ip string) netip.AddrPort { return netip.AddrPortFrom(netip.MustParseAddr(ip), freePort(k.t)) }
	a, b := addr("127.0.0.4"), addr("127.0.0.5")
	errs, out := make(chan error, 2), k.t.TempDir()
	run := func(user string, sip, proxy netip.AddrPort, steps string) {
		dir := filepath.Join(out, user)
		c := sipua.Call{User: user, SIP: sip, Proxy: proxy, RTP: freePort(k.t), Play: playfile.Spec{UA: user, Freq: tone.Frequencies[0], Amplitude: g0a.ToneAmplitude, Seconds: 60}}
		err := os.Mkdir(dir, 0o755)
		if err == nil && steps != "" {
			c.Steps, err = sipua.ReadScript(strings.NewReader(steps))
		}
		if err != nil {
			k.t.Fatal(err)
		}
		go func() { errs <- c.Run(k.t.Context(), dir) }()
	}
	run("callee", b, k.sip, callee)
	run("caller", a, via, strings.Replace(caller, "CALLEE", b.String(), 1))
	for range 2 {
		select {
		case err := <-errs:
			if err != nil {
				k.t.Error(err)
			}
		case <-time.After(60 * time.Second):
			k.t.Fatal("the call did not end")
		}
	}
	f, err := os.Open(filepath.Join(out, "caller", "steps.jsonl"))
	var s struct{ CallID string }
	if err == nil {
		err = errors.Join(json.NewDecoder(f).Decode(&s), f.Close())
	}
	if err != nil || s.CallID == "" {
		k.t.Fatalf("no Call-ID in steps.jsonl: %v", err)
	}
	return s.CallID
}

// Calls from a caller behind the lab's proxy, ended by either side: with
// the proxy declared each record proves its call's end, and without it the
// caller's side is marked and gives none.
func TestG2LabProxy(t *testing.T) {
	for name, declared := range map[string]bool{"declared": true, "undeclared": false} {
		t.Run(name, func(t *testing.T) {
			b := newNGBackend(t, false)
			cfg, list := kamailio.G2, uaList
			if declared {
				cfg, list = append([]byte("#!define WITH_INTERMEDIARIES\n"), cfg...), proxyList
			}
			k := startCfg(t, cfg, list, b.sock(1))
			k.open(map[int]string{1: "1:1:claim-1:ep-1"})
			via := k.startLabProxy()
			const call, bye = `[{"id": "call", "action": "invite", "to": "sip:callee@CALLEE"}`, `{"id": "end", "action": "bye", "delay": "1s"}`
			for side, id := range map[string]string{
				"caller": k.scripted(via, call+","+bye+"]", ""),
				"callee": k.scripted(via, call+"]", `[{"id": "answer", "action": "answer"},`+bye+"]"),
			} {
				if declared {
					k.settled(id)
					continue
				}
				got := []string{"cm", "er"}
				if side == "callee" {
					got = []string{"cm", "eb"}
				}
				wantItems(t, k.recordWith(id, got...), got, []string{"cb", "cr"})
				k.wantIntermediary("c", id)
			}
		})
	}
}
