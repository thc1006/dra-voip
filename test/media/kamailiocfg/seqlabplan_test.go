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
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// answered returns the calls that are up in Kamailio, by Call-ID, with the
// second in which each was answered.
func (s *seqLab) answered() map[string]int64 {
	s.t.Helper()
	return answeredIn(string(s.k.kamcmd("dlg.list")))
}

// answeredIn reads what kamcmd prints of dlg.list.
func answeredIn(list string) map[string]int64 {
	up := map[string]int64{}
	var call, state string
	for l := range strings.Lines(list) {
		switch name, v, _ := strings.Cut(strings.TrimSpace(l), ": "); name {
		case "call-id":
			call, state = v, ""
		case "state":
			state = v
		case "start_ts":
			// 4 is a call with its ACK.
			if at, err := strconv.ParseInt(v, 10, 64); err == nil && state == "4" {
				up[call] = at
			}
		}
	}
	return up
}

func TestAnsweredIn(t *testing.T) {
	list := "{\ncall-id: a\nstate: 4\nstart_ts: 10\ncaller: {\ntag: 1\n}\n}\n{\ncall-id: b\nstate: 2\nstart_ts: 0\n}\n"
	if got := answeredIn(list); len(got) != 1 || got["a"] != 10 {
		t.Errorf("answered: %v, want only a", got)
	}
}

// refusedOffer drops the two lines that Kamailio logs for an offer which it
// has no set for, if they came during a reload.
func (s *seqLab) refusedOffer(errs []string) []string {
	at := func(i int) string { t, _, _ := strings.Cut(errs[i], " "); return t }
	s.mu.Lock()
	reload := s.reload
	s.mu.Unlock()
	if len(errs) == 2 && strings.Contains(errs[0], "failed to select new") && strings.Contains(errs[1], "no available proxies") &&
		reload[0] != "" && at(0) >= reload[0] && at(1) <= reload[1] {
		s.note("observer", "an offer was refused during the reload")
		return nil
	}
	return errs
}

// addBlock has dra-voip-plan add a block to the first record, and returns
// the block.
func (s *seqLab) addBlock(records *kube.EO) v1alpha1.BlockEntry {
	s.t.Helper()
	eos, err := records.List(s.t.Context(), metav1.ListOptions{})
	if err != nil {
		s.t.Fatal(err)
	}
	b, err := json.Marshal(eos)
	if err != nil {
		s.t.Fatal(err)
	}
	dir, name := s.t.TempDir(), eos.Items[0].Name
	list, file := filepath.Join(dir, "list.json"), filepath.Join(dir, "plan.json")
	if err := os.WriteFile(list, b, 0o600); err != nil {
		s.t.Fatal(err)
	}
	b, err = exec.CommandContext(s.t.Context(), filepath.Join(s.dir, "m04"), "plan", list, name).Output()
	if err != nil {
		s.t.Fatalf("m04 plan: %v", err)
	}
	var p plan.Output
	if err := json.Unmarshal(b, &p); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(file, b, 0o600); err != nil {
		s.t.Fatal(err)
	}
	out, err := exec.CommandContext(s.t.Context(), filepath.Join(s.dir, "dra-voip-plan"), "add-block", "-plan", file, "-record", name,
		"-witness-source", "kamailio", "-kubeconfig", filepath.Join(s.dir, "kubeconfig")).CombinedOutput()
	s.note("observer", "add-block: %v %q", err, out)
	if err != nil {
		s.t.Fatalf("add-block: %v\n%s", err, out)
	}
	blocks := p.Records[0].Blocks
	return blocks[len(blocks)-1]
}

// TestLabPlanReload is sequence 9 of #2948 on the lab: dra-voip-plan adds a
// block, and the chart's executor writes its set to the set database and
// reloads Kamailio's sets, while SIPp's calls are up. A call answered before
// the reload ends after it.
func TestLabPlanReload(t *testing.T) {
	s := newSeqLab(t)
	cfg, err := kube.RESTConfig(filepath.Join(s.dir, "kubeconfig"))
	if err != nil {
		t.Fatal(err)
	}
	records, err := kube.NewEO(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.allow = s.refusedOffer
	s.candidate(s.term().Spec.Term, true)
	s.applied(s.authority().Spec)
	s.run(map[int]seqBody{9: func(_ seqSlot, rng *rand.Rand) v1alpha1.SetAuthoritySpec {
		s.wait(rng)
		// The newest call lasts the longest.
		var call string
		if !eventuallyWithin(time.Minute, func() bool {
			up := s.answered()
			for c, at := range up {
				if call == "" || at > up[call] {
					call = c
				}
			}
			return call != ""
		}) {
			s.t.Fatal("no call is up")
		}
		s.fact("call-up", "%s", call)
		s.mu.Lock()
		s.reload = [2]string{}
		s.mu.Unlock()
		block := s.addBlock(records)
		id := block.KamailioSetID
		s.fact("set-added", "set %d", id)
		if _, ok := s.answered()[call]; !ok {
			s.t.Errorf("%s is not up after the reload", call)
		} else {
			s.note("observer", "%s is still up", call)
		}
		s.mu.Lock()
		if s.reload[1] == "" {
			s.t.Errorf("no reload for set %d", id)
		}
		s.mu.Unlock()
		if got := strings.TrimSpace(string(s.mustVM("dbset", fmt.Sprint(id)))); got != "1" {
			s.t.Errorf("the set database has %q rows of set %d, want 1", got, id)
		} else {
			s.fact("set-in-database", "set %d", id)
		}
		sa, err := s.sets.Get(s.t.Context(), v1alpha1.SetAuthorityName(id))
		if err != nil || sa.Status.ReadBack != "Matched" || sa.Status.Revision != sa.Spec.Revision || sa.Spec.Candidate {
			s.t.Errorf("set %d: %+v, %v; want it read back and no candidate", id, sa, err)
		}
		member := plan.NewSet(block).Spec.Member
		if got := rpcStructs(s.k.kamcmd("rtpengine.show", member)); len(got) != 1 || got[0]["set"] != fmt.Sprint(id) {
			s.t.Errorf("rtpengine.show %s: %v, want set %d", member, got, id)
		}
		if !eventuallyWithin(2*time.Minute, func() bool { _, ok := s.answered()[call]; return !ok }) {
			s.t.Fatalf("%s does not end", call)
		}
		s.fact("call-down", "%s", call)
		return s.authority().Spec
	}})
}
