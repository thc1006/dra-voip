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
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/topology"
)

func TestRunT1(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1764806400, 0)}
	f := m01Host(t)
	d, log := portBlockDeps(t, f, clk)
	t.Setenv("LISTING", `table inet dravoip {
	chain in {
		`+holdMatch+` counter packets 9 bytes 1800 drop comment "dravoip:unblock" # handle 4
	}
}`)
	s, err := runT1(t.Context(), d, runDir(t), "r1", m01, "/bin/nftclock", 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	callsInOrder(t, f.calls(), "nft start run -i --rm --pull=never --name dravoip-g0a-nft-helper", run("ua-b "), run("ua-a "),
		"connected", "sleep 200ms", "call ended")
	hold := "add rule inet dravoip in " + holdMatch + ` counter drop comment "dravoip:unblock"`
	release := "replace rule inet dravoip in handle 4 " + holdMatch + ` counter comment "dravoip:unblock"`
	b, _ := os.ReadFile(log)
	if want := "prep " + hold + "\nlist list table inet dravoip\ninject unblock " + release + "\n"; !strings.HasSuffix(string(b), want) {
		t.Errorf("nftclock got:\n%s\nwant it to end in:\n%s", b, want)
	}
	if len(s.Call.Injections) != 1 {
		t.Fatalf("injections %+v, want one", s.Call.Injections)
	}
	if in := s.Call.Injections[0]; !in.Observed || in.Kind != "unblock" || in.Rule != release || in.NFTCounter != nil {
		t.Errorf("injection %+v", in)
	}
	if len(s.Problems) > 0 {
		t.Errorf("problems %q", s.Problems)
	}
}

func TestRunT1NoDelay(t *testing.T) {
	f := m01Host(t)
	s, err := runT1(t.Context(), m01Deps(t, f), runDir(t), "r1", m01, "/bin/nftclock", 0)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(f.calls(), func(c string) bool { return strings.HasPrefix(c, "nft start") }) || len(s.Call.Injections) > 0 {
		t.Errorf("a delay of 0 started nftclock or injected: %+v", s.Call.Injections)
	}
}

func TestT1Match(t *testing.T) {
	if got, err := t1Match(topology.G0a(), m01); err != nil || got != holdMatch {
		t.Errorf("t1Match = %q, %v; want %q", got, err, holdMatch)
	}
}
