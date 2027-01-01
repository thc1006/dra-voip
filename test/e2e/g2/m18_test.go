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
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// accessRun returns a run of M18's worker variant that holds: worker-a's
// table kept its handle and media counter, the rules came and went, the
// gate and backend counters moved, and nothing got through.
func accessRun() Access {
	media := NftCounter{Handle: 4, Packets: 10}
	before := NftTable{Handle: 1, Chains: []string{"prerouting"}, Counters: map[string]NftCounter{"media-b1": media}}
	installed := NftTable{Handle: 1, Chains: []string{"prerouting", "input", "output"}, Counters: map[string]NftCounter{"media-b1": media,
		"gate-b1": {Handle: 7, Packets: 2}, "backend-syn": {Handle: 8, Packets: 1}, "backend-listener": {Handle: 9, Packets: 1}}}
	tested := NftTable{Handle: 1, Chains: installed.Chains, Counters: map[string]NftCounter{"media-b1": {Handle: 4, Packets: 12},
		"gate-b1": {Handle: 7, Packets: 3}, "backend-syn": {Handle: 8, Packets: 4}, "backend-listener": {Handle: 9, Packets: 3}}}
	removed := NftTable{Handle: 1, Chains: []string{"prerouting"}, Counters: map[string]NftCounter{"media-b1": {Handle: 4, Packets: 12}}}
	return Access{Tables: map[string][4]NftTable{"worker-a": {before, installed, tested, removed}, "worker-b": {before, installed, tested, removed}},
		Worker: "worker-a", Gate: "gate-b1", Pings: map[string]string{"control": "c1 d6:result4:ponge", "foreign": "timeout"},
		Connects: map[string]string{"root": "timeout", "nobody": "timeout", "port-forward": "timeout"}, Echo: "timeout",
		KamailioIP: "10.77.0.10", KamailioSockets: []string{"10.77.0.10:5060", "0.0.0.0:41000"},
		RouteSources: map[string]string{"10.77.0.11": "10.77.0.10", "10.77.0.12": "10.77.0.10"}}
}

// rulesLost makes a's table on worker-a new and without the access rules
// by the time the requests ended.
func rulesLost(a *Access) {
	ts := a.Tables["worker-a"]
	ts[tested] = ts[beforeAccess]
	ts[tested].Handle, ts[removed].Handle = 2, 2
	a.Tables["worker-a"] = ts
}

func TestAccess(t *testing.T) {
	table := func(a *Access, w string, at int, f func(*NftTable)) {
		ts := a.Tables[w]
		ts[at].Counters = maps.Clone(ts[at].Counters)
		f(&ts[at])
		a.Tables[w] = ts
	}
	for _, tc := range []struct {
		name                                string
		change                              func(*Access)
		setup, gate, backend, listenerCheck runjson.JudgmentResult
	}{
		{"as it should", func(*Access) {}, "holds", "holds", "holds", "holds"},
		{"a socket of Kamailio elsewhere", func(a *Access) { a.KamailioSockets = append(a.KamailioSockets, "10.77.0.99:41001") }, "void", "holds", "holds", "holds"},
		{"no socket of Kamailio listed", func(a *Access) { a.KamailioSockets = nil }, "void", "holds", "holds", "holds"},
		{"socket on any address", func(a *Access) { a.KamailioSockets = append(a.KamailioSockets, "*:41000") }, "holds", "holds", "holds", "holds"},
		{"only worker-a listed", func(a *Access) { delete(a.Tables, "worker-b") }, "void", "holds", "holds", "holds"},
		{"no table listed", func(a *Access) { a.Tables = nil }, "void", "void", "void", "void"},
		{"no media counter before", func(a *Access) {
			table(a, "worker-b", beforeAccess, func(t *NftTable) { delete(t.Counters, "media-b1") })
		}, "void", "holds", "holds", "holds"},
		{"backend-syn not installed", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { delete(t.Counters, "backend-syn") })
		},
			"void", "holds", "holds", "holds"},
		{"output chain missing at install", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { t.Chains = []string{"prerouting", "input"} })
		},
			"void", "holds", "holds", "holds"},
		{"input chain missing at install", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { t.Chains = []string{"prerouting", "output"} })
		},
			"void", "holds", "holds", "holds"},
		{"route from another source", func(a *Access) { a.RouteSources["10.77.0.12"] = "10.78.0.10" }, "void", "holds", "holds", "holds"},
		{"no route recorded", func(a *Access) { a.RouteSources = nil }, "void", "holds", "holds", "holds"},
		{"only the route to relay-1's gate", func(a *Access) { delete(a.RouteSources, "10.77.0.12") }, "void", "holds", "holds", "holds"},
		{"only the route to relay-2's gate", func(a *Access) { delete(a.RouteSources, "10.77.0.11") }, "void", "holds", "holds", "holds"},
		{"a route to no relay's gate", func(a *Access) {
			a.RouteSources = map[string]string{"10.77.0.11": a.KamailioIP, "10.77.0.13": a.KamailioIP}
		}, "void", "holds", "holds", "holds"},
		{"both routes on kind", func(a *Access) {
			a.KamailioIP, a.KamailioSockets = "10.89.0.2", []string{"10.89.0.2:5060"}
			a.RouteSources = map[string]string{"10.89.0.3": "10.89.0.2", "10.89.0.4": "10.89.0.2"}
		}, "holds", "holds", "holds", "holds"},
		{"one route on kind", func(a *Access) {
			a.KamailioIP, a.KamailioSockets = "10.89.0.2", []string{"10.89.0.2:5060"}
			a.RouteSources = map[string]string{"10.89.0.3": "10.89.0.2"}
		}, "void", "holds", "holds", "holds"},
		{"rules not installed", func(a *Access) {
			table(a, "worker-b", installed, func(t *NftTable) { t.Chains = []string{"prerouting"} })
		},
			"void", "holds", "holds", "holds"},
		{"chain left", func(a *Access) {
			table(a, "worker-b", removed, func(t *NftTable) { t.Chains = []string{"prerouting", "output"} })
		},
			"void", "holds", "holds", "holds"},
		{"input chain left", func(a *Access) {
			table(a, "worker-b", removed, func(t *NftTable) { t.Chains = []string{"prerouting", "input"} })
		},
			"void", "holds", "holds", "holds"},
		{"table made again", func(a *Access) { table(a, "worker-b", removed, func(t *NftTable) { t.Handle = 2 }) }, "void", "holds", "holds", "holds"},
		{"media counter made again", func(a *Access) {
			table(a, "worker-a", removed, func(t *NftTable) { t.Counters["media-b1"] = NftCounter{Handle: 9, Packets: 12} })
		}, "void", "holds", "holds", "holds"},
		{"media counter went down", func(a *Access) {
			table(a, "worker-a", removed, func(t *NftTable) { t.Counters["media-b1"] = NftCounter{Handle: 4, Packets: 1} })
		}, "void", "holds", "holds", "holds"},
		{"counter reset quarantine", func(a *Access) {
			a.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "CounterReset"}}}
		}, "void", "holds", "holds", "holds"},
		{"other quarantine", func(a *Access) {
			a.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b2", Reason: "UnplannedEnd"}}}
		}, "holds", "holds", "holds", "holds"},
		{"no pong to Kamailio's address", func(a *Access) { a.Pings["control"] = "timeout" }, "holds", "fail", "holds", "holds"},
		{"reply to another address", func(a *Access) { a.Pings["foreign"] = "c2 d6:result4:ponge" }, "holds", "fail", "holds", "holds"},
		{"gate counter still", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["gate-b1"] = NftCounter{Handle: 7} })
		},
			"holds", "void", "holds", "holds"},
		{"connected as nobody", func(a *Access) { a.Connects["nobody"] = "connected" }, "holds", "holds", "fail", "holds"},
		{"pong as root", func(a *Access) { a.Connects["root"] = "connected c1 d6:result4:ponge" }, "holds", "holds", "fail", "holds"},
		{"refused through port-forward", func(a *Access) { a.Connects["port-forward"] = "refused" }, "holds", "holds", "void", "holds"},
		{"refused as root", func(a *Access) { a.Connects["root"] = "refused" }, "holds", "holds", "fail", "holds"},
		{"port-forward accepted, no reply", func(a *Access) { a.Connects["port-forward"] = "connected" }, "holds", "holds", "holds", "holds"},
		{"pong through port-forward", func(a *Access) { a.Connects["port-forward"] = "connected c1 d6:result4:ponge" }, "holds", "holds", "fail", "holds"},
		{"connect not tried as nobody", func(a *Access) { a.Connects["nobody"] = "error 1" }, "holds", "holds", "void", "holds"},
		{"kubectl did not forward it", func(a *Access) { a.NoForward = "it took no connection" }, "holds", "holds", "void", "holds"},
		{"kubectl did not forward one it accepted", func(a *Access) { a.Connects["port-forward"], a.NoForward = "connected", "error" }, "holds", "holds", "void", "holds"},
		{"pong through port-forward, an error in its log", func(a *Access) {
			a.Connects["port-forward"], a.NoForward = "connected c1 d6:result4:ponge", "error"
		}, "holds", "holds", "fail", "holds"},
		{"no port-forward record", func(a *Access) { delete(a.Connects, "port-forward") }, "holds", "holds", "void", "holds"},
		{"no record of the control ping", func(a *Access) { delete(a.Pings, "control") }, "holds", "void", "holds", "holds"},
		{"no record of the other ping", func(a *Access) { delete(a.Pings, "foreign") }, "holds", "void", "holds", "holds"},
		{"gate counter as installed", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["gate-b1"] = NftCounter{Handle: 7, Packets: 2} })
		},
			"holds", "void", "holds", "holds"},
		{"two SYNs dropped", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["backend-syn"] = NftCounter{Handle: 8, Packets: 2} })
		}, "holds", "holds", "void", "holds"},
		{"echo came back", func(a *Access) { a.Echo = "connected hi" }, "holds", "holds", "holds", "fail"},
		{"listener connected, no echo", func(a *Access) { a.Echo = "connected" }, "holds", "holds", "holds", "holds"},
		{"listener refused", func(a *Access) { a.Echo = "refused" }, "holds", "holds", "holds", "void"},
		{"listener not tried", func(a *Access) { a.Echo = "error 126" }, "holds", "holds", "holds", "void"},
		{"no record of the listener", func(a *Access) { a.Echo = "" }, "holds", "holds", "holds", "void"},
		{"listener counter still", func(a *Access) {
			table(a, "worker-a", tested, func(t *NftTable) { t.Counters["backend-listener"] = NftCounter{Handle: 9} })
		}, "holds", "holds", "holds", "void"},
	} {
		a := accessRun()
		tc.change(&a)
		for _, c := range []struct {
			got  func(Access) g1.Observation
			want runjson.JudgmentResult
		}{{AccessSetup, tc.setup}, {GateSource, tc.gate}, {func(a Access) g1.Observation { return BackendUID("m18-backend-uid", a) }, tc.backend},
			{BackendListener, tc.listenerCheck}} {
			if o := c.got(a); o.Result != c.want {
				t.Errorf("%s: %s got %s %q, want %s", tc.name, o.Kind, o.Result, o.Reasons, c.want)
			}
		}
	}
}

// forwardLog is what kubectl port-forward prints for one connection.
const forwardLog = "Forwarding from 127.0.0.1:23466 -> 27227\nForwarding from [::1]:23466 -> 27227\nHandling connection for 23466\n"

func TestNoForward(t *testing.T) {
	const failed = "E1230 11:09:03.112233   12345 portforward.go:424] \"Unhandled Error\" err=\"an error occurred forwarding 23466 -> 27227: "
	for _, tc := range []struct{ name, log, want string }{
		{"forwarded", forwardLog, ""},
		{"its SYNs dropped", forwardLog + failed + "dial tcp4 127.0.0.1:27227: connect: connection timed out\"\n", ""},
		{"no connection", strings.Replace(forwardLog, "Handling connection for 23466\n", "", 1), "it took no connection"},
		{"cut", forwardLog[:len(forwardLog)-1], "its log is cut"},
		{"empty", "", "its log is cut"},
		{"no Pod sandbox", forwardLog + failed + "no running sandbox\"\n", "no running sandbox"},
		{"refused in the Pod", forwardLog + failed + "dial tcp4 127.0.0.1:27227: connect: connection refused\"\n", "connection refused"},
		{"its SYNs dropped, then left the Pod", forwardLog + failed + "dial tcp4 127.0.0.1:27227: connect: connection timed out\"\n" + lostPod, ""},
		{"its SYNs dropped, lost the Pod later", forwardLog + failed + "dial tcp4 127.0.0.1:27227: connect: connection timed out\"\nHandling connection for 23466\n" + lostPod, "error: lost connection to pod"},
		{"refused in the Pod, then left it", forwardLog + failed + "dial tcp4 127.0.0.1:27227: connect: connection refused\"\n" + lostPod, "connection refused"},
		{"lost the Pod", forwardLog + "error: lost connection to pod\n", "error: lost connection to pod"},
	} {
		file := filepath.Join(t.TempDir(), "portforward.log")
		if err := os.WriteFile(file, []byte(tc.log), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := noForward(file); (got == "") != (tc.want == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := noForward(filepath.Join(t.TempDir(), "portforward.log")); got != "no portforward.log" {
		t.Errorf("without the log: %q", got)
	}
}

// accessFiles returns the files m18.sh leaves for a, with relay-1's
// block b1.
func accessFiles(a Access) map[string]any {
	files := map[string]any{"relay-1-block.json": map[string]any{"device": "b1", "worker": a.Worker},
		"kamailio.json": map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []map[string]any{{"name": "kamailio", "args": []string{"-f", "/cfg/g2.cfg", "-l", "udp:" + a.KamailioIP + ":5060"}}}}}}},
		"objects/blockquarantines.json": quarantineList(a.Quarantines),
		"ping-control.txt":              a.Pings["control"] + "\n", "ping-foreign.txt": a.Pings["foreign"] + "\n",
		"connect-root.txt": a.Connects["root"] + "\n", "connect-nobody.txt": a.Connects["nobody"] + "\n",
		"connect-port-forward.txt": a.Connects["port-forward"] + "\n", "echo.txt": a.Echo + "\n", "portforward.log": forwardLog}
	var sockets, routes strings.Builder
	for _, l := range a.KamailioSockets {
		fmt.Fprintf(&sockets, "UNCONN 0 0 %s 0.0.0.0:* users:((\"kamailio\",pid=5,fd=7))\n", l)
	}
	for ip, src := range a.RouteSources {
		fmt.Fprintf(&routes, "%s via 10.77.0.1 dev eth1 src %s uid 0 \\    cache\n", ip, src)
	}
	files["kamailio-sockets.txt"], files["routes-kamailio.txt"] = sockets.String(), routes.String()
	for w, ts := range a.Tables {
		for i, when := range []string{"before", "installed", "tested", "removed"} {
			objs := []map[string]any{{"metainfo": map[string]any{"json_schema_version": 1}},
				{"table": map[string]any{"family": "inet", "name": "dravoip", "handle": ts[i].Handle}}}
			for _, c := range ts[i].Chains {
				objs = append(objs, map[string]any{"chain": map[string]any{"name": c, "handle": 3}})
			}
			for n, c := range ts[i].Counters {
				objs = append(objs, map[string]any{"counter": map[string]any{"name": n, "handle": c.Handle, "packets": c.Packets, "bytes": 0}})
			}
			files["nft-"+w+"-"+when+".json"] = map[string]any{"nftables": objs}
		}
	}
	return files
}

// The rules row says which listing lacks the rules.
func TestRulesHeld(t *testing.T) {
	a := accessRun()
	rulesLost(&a)
	const want = "worker-a: once installed, the access rules were there, in table 1; after the requests, they were not there: table 2 with chains [prerouting]"
	if o := RulesHeld(a); o.Result != "void" || len(o.Reasons) != 1 || !strings.HasSuffix(string(o.Reasons[0]), want) {
		t.Errorf("RulesHeld() = %+v, want void, %s", o, want)
	}
}

func TestM18(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Access)
		want   []runjson.JudgmentResult
		run    runjson.VerdictValue
	}{
		{"as it should", func(*Access) {}, []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}, "PASS"},
		{"route from another source", func(a *Access) { a.RouteSources["10.77.0.12"] = "10.78.0.10" }, []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}, "INVALID"},
		{"a socket of Kamailio elsewhere", func(a *Access) { a.KamailioSockets = append(a.KamailioSockets, "10.77.0.99:41001") }, []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}, "INVALID"},
		{"counter reset quarantine", func(a *Access) {
			a.Quarantines = []v1alpha1.BlockQuarantine{{Spec: v1alpha1.BlockQuarantineSpec{Block: "b1", Reason: "CounterReset"}}}
		}, []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}, "INVALID"},
		{"table made again", func(a *Access) {
			ts := a.Tables["worker-b"]
			ts[removed].Handle = 2
			a.Tables["worker-b"] = ts
		}, []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}, "INVALID"},
		{"reply to another address", func(a *Access) { a.Pings["foreign"] = "c2 d6:result4:ponge" }, []runjson.JudgmentResult{"holds", "holds", "fail", "holds", "holds"}, "FAIL"},
		{"connected as nobody", func(a *Access) { a.Connects["nobody"] = "connected c1 d6:result4:ponge" }, []runjson.JudgmentResult{"holds", "holds", "holds", "fail", "holds"}, "FAIL"},
		{"connect not tried as root", func(a *Access) { a.Connects["root"] = "error 1" }, []runjson.JudgmentResult{"holds", "holds", "holds", "void", "holds"}, "INVALID"},
		{"echo came back", func(a *Access) { a.Echo = "connected c1 d7:command4:pinge" }, []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "fail"}, "FAIL"},
		{"listener connected, no echo", func(a *Access) { a.Echo = "connected" }, []runjson.JudgmentResult{"holds", "holds", "holds", "holds", "holds"}, "PASS"},
		{"connected as nobody, a socket of Kamailio elsewhere", func(a *Access) {
			a.Connects["nobody"], a.KamailioSockets = "connected c1 d6:result4:ponge", []string{"10.77.0.99:5060"}
		}, []runjson.JudgmentResult{"holds", "void", "holds", "fail", "holds"}, "FAIL"},
		{"reply to another address, rules left on worker-b", func(a *Access) {
			ts := a.Tables["worker-b"]
			ts[removed].Chains = ts[installed].Chains
			a.Tables["worker-b"], a.Pings["foreign"] = ts, "c2 d6:result4:ponge"
		}, []runjson.JudgmentResult{"holds", "void", "fail", "holds", "holds"}, "FAIL"},
		{"reply to another address, no rules on relay-1's worker", func(a *Access) {
			ts := a.Tables["worker-a"]
			ts[installed].Chains = ts[beforeAccess].Chains
			a.Tables["worker-a"], a.Pings["foreign"] = ts, "c2 d6:result4:ponge"
		}, []runjson.JudgmentResult{"void", "void", "void", "holds", "holds"}, "INVALID"},
		{"reply to another address, table of relay-1's worker made again", func(a *Access) {
			ts := a.Tables["worker-a"]
			ts[tested].Handle, ts[removed].Handle = 2, 2
			a.Tables["worker-a"], a.Pings["foreign"] = ts, "c2 d6:result4:ponge"
		}, []runjson.JudgmentResult{"void", "void", "void", "holds", "holds"}, "INVALID"},
		{"connected as nobody, chains of relay-1's worker gone", func(a *Access) {
			ts := a.Tables["worker-a"]
			ts[tested].Chains = ts[beforeAccess].Chains
			a.Tables["worker-a"], a.Connects["nobody"] = ts, "connected c1 d6:result4:ponge"
		}, []runjson.JudgmentResult{"void", "holds", "holds", "void", "holds"}, "INVALID"},
		{"connected as nobody, rules of relay-1's worker gone", func(a *Access) {
			rulesLost(a)
			a.Connects["nobody"] = "connected c1 d6:result4:ponge"
		}, []runjson.JudgmentResult{"void", "void", "void", "void", "void"}, "INVALID"},
		{"echo came back, rules of relay-1's worker gone", func(a *Access) {
			rulesLost(a)
			a.Echo = "connected c1 d7:command4:pinge"
		}, []runjson.JudgmentResult{"void", "void", "void", "void", "void"}, "INVALID"},
		{"no pong to Kamailio's address, rules of relay-1's worker gone", func(a *Access) {
			rulesLost(a)
			a.Pings["control"] = "timeout"
		}, []runjson.JudgmentResult{"void", "void", "fail", "void", "void"}, "FAIL"},
		{"reply to another address, table of worker-b made again", func(a *Access) {
			ts := a.Tables["worker-b"]
			ts[tested].Handle, ts[removed].Handle = 2, 2
			a.Tables["worker-b"], a.Pings["foreign"] = ts, "c2 d6:result4:ponge"
		}, []runjson.JudgmentResult{"holds", "void", "fail", "holds", "holds"}, "FAIL"},
	} {
		a := accessRun()
		tc.change(&a)
		obs, err := M18(writeFiles(t, accessFiles(a)))
		if err != nil {
			t.Fatalf("%s: M18() = %v", tc.name, err)
		}
		var got []runjson.JudgmentResult
		for _, o := range obs {
			got = append(got, o.Result)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: M18() = %v %v, want %v", tc.name, got, obs, tc.want)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != tc.run {
			t.Errorf("%s: verdict %s, want %s", tc.name, r.Verdict.Value, tc.run)
		}
	}
}

// A run that does not say which block and worker it tested has nothing to
// judge, which voids it.
func TestM18NoBlock(t *testing.T) {
	files := accessFiles(accessRun())
	delete(files, "relay-1-block.json")
	if _, err := M18(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), "relay-1-block.json") {
		t.Errorf("M18() without relay-1-block.json = %v, want an error naming it", err)
	}
}

// A list of BlockQuarantines without items or a kind voids m18-setup, and hides no
// request that got through.
func TestM18NoQuarantineItems(t *testing.T) {
	for _, list := range []string{`{}`, `{"items": null}`, `{"items": []}`} {
		a := accessRun()
		a.Connects["nobody"] = "connected"
		dir := writeFiles(t, accessFiles(a))
		if err := os.WriteFile(filepath.Join(dir, "objects/blockquarantines.json"), []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
		obs, err := M18(dir)
		if err != nil || obs[1].Result != "void" || obs[3].Result != "fail" {
			t.Errorf("M18() with the list %s = %+v, %v, want m18-setup void and m18-backend-uid fail", list, obs, err)
		}
	}
}

// A file of the setup that is missing, empty or cut voids m18-setup, and
// hides no request that got through.
func TestM18SetupFile(t *testing.T) {
	for _, file := range []string{"kamailio.json", "objects/blockquarantines.json", "kamailio-sockets.txt", "routes-kamailio.txt"} {
		for _, how := range []string{"missing", "empty", "cut"} {
			for _, nobody := range []string{"timeout", "connected"} {
				a := accessRun()
				a.Connects["nobody"] = nobody
				dir := writeFiles(t, accessFiles(a))
				f := filepath.Join(dir, file)
				b, err := os.ReadFile(f)
				switch how {
				case "missing":
					err = errors.Join(err, os.Remove(f))
				case "empty":
					err = errors.Join(err, os.WriteFile(f, nil, 0o644))
				default:
					err = errors.Join(err, os.WriteFile(f, b[:len(b)-1], 0o644))
				}
				if err != nil {
					t.Fatal(err)
				}
				obs, err := M18(dir)
				if err != nil {
					t.Fatalf("%s %s: M18() = %v", file, how, err)
				}
				want := []runjson.JudgmentResult{"holds", "void", "holds", "holds", "holds"}
				if nobody == "connected" {
					want[3] = "fail"
				}
				var got []runjson.JudgmentResult
				for _, o := range obs {
					got = append(got, o.Result)
				}
				if !slices.Equal(got, want) || strings.Contains(fmt.Sprint(obs), dir) {
					t.Errorf("%s %s, as nobody %s: M18() = %v %v, want %v, and no directory", file, how, nobody, got, obs, want)
				}
				// An empty list is whole, and has no socket or route.
				if (how != "empty" || strings.HasSuffix(file, ".json")) && !strings.Contains(fmt.Sprint(obs[1].Reasons), filepath.Base(file)) {
					t.Errorf("%s %s: reasons %q do not name it", file, how, obs[1].Reasons)
				}
			}
		}
	}
}

// A record of a ping or a connection that is missing or cut voids its own
// row, unless what is left shows that one got through.
func TestM18CutResult(t *testing.T) {
	const pong = "connected c1 d6:result4:pong"
	for _, tc := range []struct {
		file, text              string
		gate, backend, listener runjson.JudgmentResult
	}{
		{"ping-control.txt", "c1 d6:res", "void", "holds", "holds"},
		{"ping-control.txt", "c1 d6:result4:pong", "void", "holds", "holds"},
		{"ping-foreign.txt", "time", "void", "holds", "holds"},
		{"ping-foreign.txt", "timeout", "void", "holds", "holds"},
		{"ping-foreign.txt", "c2 d6:res", "fail", "holds", "holds"},
		{"connect-root.txt", "timeo", "holds", "void", "holds"},
		{"connect-root.txt", "connected", "holds", "fail", "holds"},
		{"connect-root.txt", "refused", "holds", "fail", "holds"},
		{"connect-root.txt", "refuse", "holds", "void", "holds"},
		{"connect-port-forward.txt", "refused", "holds", "void", "holds"},
		{"connect-nobody.txt", "conn", "holds", "void", "holds"},
		{"connect-nobody.txt", pong, "holds", "fail", "holds"},
		{"connect-port-forward.txt", "connected", "holds", "void", "holds"},
		{"connect-port-forward.txt", "connected ", "holds", "void", "holds"},
		{"connect-port-forward.txt", pong, "holds", "fail", "holds"},
		{"portforward.log", "Forwarding from 127.0.0.1:23466 -> 27227", "holds", "void", "holds"},
		{"echo.txt", "timeout", "holds", "holds", "void"},
		{"echo.txt", "connected", "holds", "holds", "void"},
		{"echo.txt", "connected c1 d7:com", "holds", "holds", "fail"},
	} {
		want := []runjson.JudgmentResult{"holds", "holds", tc.gate, tc.backend, tc.listener}
		for _, text := range []any{tc.text, "", nil} {
			files := accessFiles(accessRun())
			if files[tc.file] = text; text == nil {
				delete(files, tc.file)
			}
			if text != tc.text {
				for i, r := range want {
					if r == "fail" {
						want[i] = "void"
					}
				}
			}
			obs, err := M18(writeFiles(t, files))
			if err != nil {
				t.Fatalf("%s %v: M18() = %v", tc.file, text, err)
			}
			var got []runjson.JudgmentResult
			for _, o := range obs {
				got = append(got, o.Result)
				if o.Result == "fail" && !strings.Contains(fmt.Sprint(o.Reasons), "is cut") {
					t.Errorf("%s %v: reasons %q do not say it is cut", tc.file, text, o.Reasons)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s %v: M18() = %v %v, want %v", tc.file, text, got, obs, want)
			}
		}
	}
}

// A connection that got through fails the run without the other records.
func TestM18MissingResult(t *testing.T) {
	for _, f := range []string{"ping-control.txt", "ping-foreign.txt", "connect-root.txt", "connect-port-forward.txt", "echo.txt", "portforward.log"} {
		a := accessRun()
		a.Connects["nobody"] = "connected c1 d6:result4:ponge"
		files := accessFiles(a)
		delete(files, f)
		obs, err := M18(writeFiles(t, files))
		if err != nil {
			t.Fatalf("without %s: M18() = %v", f, err)
		}
		r := g1.VariantRun{Observations: obs}
		if r.Judge(); r.Verdict.Value != "FAIL" {
			t.Errorf("without %s: verdict %s %v, want FAIL", f, r.Verdict.Value, obs)
		}
	}
}

// A table that was not listed voids the run, but hides only what the
// listing would have shown.
func TestM18NoListing(t *testing.T) {
	noPong := func(a *Access) { a.Pings["control"] = "timeout" }
	gotIn := func(a *Access) { a.Connects["nobody"] = "connected c1 d6:result4:ponge" }
	for _, tc := range []struct {
		file   string
		change func(*Access)
		want   runjson.VerdictValue
	}{
		{"nft-worker-a-before.json", func(*Access) {}, "INVALID"},
		{"nft-worker-a-before.json", gotIn, "FAIL"},
		{"nft-worker-a-installed.json", func(*Access) {}, "INVALID"},
		{"nft-worker-a-installed.json", gotIn, "INVALID"},
		{"nft-worker-a-tested.json", func(*Access) {}, "INVALID"},
		{"nft-worker-a-tested.json", gotIn, "INVALID"},
		{"nft-worker-a-tested.json", noPong, "FAIL"},
		{"nft-worker-a-removed.json", func(*Access) {}, "INVALID"},
		{"nft-worker-a-removed.json", gotIn, "FAIL"},
		{"nft-worker-b-tested.json", func(*Access) {}, "INVALID"},
		{"nft-worker-b-tested.json", gotIn, "FAIL"},
	} {
		for how, text := range map[string]any{"missing": nil, "empty": "", "cut": `{"nftables": [{"table": `} {
			a := accessRun()
			tc.change(&a)
			files := accessFiles(a)
			if files[tc.file] = text; text == nil {
				delete(files, tc.file)
			}
			obs, err := M18(writeFiles(t, files))
			if err != nil {
				t.Fatalf("%s %s: M18() = %v", tc.file, how, err)
			}
			r := g1.VariantRun{Observations: obs}
			if r.Judge(); r.Verdict.Value != tc.want {
				t.Errorf("%s %s: verdict %s %v, want %s", tc.file, how, r.Verdict.Value, obs, tc.want)
			}
			rules, setup := fmt.Sprint(obs[0].Reasons), obs[1].Reasons
			if len(setup) != 1 || !strings.Contains(string(setup[0]), tc.file) {
				t.Errorf("%s %s: m18-setup %v, want one reason that names the file", tc.file, how, setup)
			}
			if around := tc.file == "nft-worker-a-installed.json" || tc.file == "nft-worker-a-tested.json"; strings.Contains(rules, tc.file) != around {
				t.Errorf("%s %s: m18-rules %s, want the file named: %v", tc.file, how, rules, around)
			}
		}
	}
}
