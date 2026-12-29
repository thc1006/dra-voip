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
	"context"
	"fmt"
	"math/rand/v2"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/internal/plan"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// reloadCtl keeps when Kamailio last took an rtpengine.reload.
type reloadCtl struct {
	executor.Ctl
	from, to time.Time
}

func (c *reloadCtl) Call(ctx context.Context, method string, params ...any) ([]binrpc.Value, error) {
	from := time.Now()
	v, err := c.Ctl.Call(ctx, method, params...)
	if method == "rtpengine.reload" && err == nil {
		c.from, c.to = from, time.Now()
	}
	return v, err
}

// TestSequencePlanReload is sequence 9 of #2948: while calls on set 7 run,
// dra-voip-plan adds a set, and the executor writes its row to the set
// database and reloads Kamailio's sets. Every offer on set 7 reaches its
// member within 1 s, and Kamailio logs no error, but for one offer during
// the reload: Kamailio 6.1.6 has no set while it reads them again.
func TestSequencePlanReload(t *testing.T) {
	runs, seed := seqRuns(t, 3)
	b := newNGBackend(t, false)
	callee := "callee@" + silentUDP(t)
	k, c, db := seqKamailio(t, b.sock(7))
	a, l := seqAPI(b)
	a.set.Spec.Candidate = true
	sas := &authorities{a.set}
	kube := l.kube()
	kube.SetAuthorities = sas
	ctl := &reloadCtl{Ctl: c}
	e := seqExecutor(t, t.TempDir(), ctl, db, kube, l)
	if err := e.Reopen(t.Context()); err != nil {
		t.Fatal(err)
	}
	uac := k.caller()
	if d, ok := offerAfter(k, uac, b, "plan-base", callee); !ok || d > time.Second {
		t.Fatalf("offer on set 7: after %v, %t; want within 1 s", d, ok)
	}
	seen, lost := 0, 0
	k.logErrors(&seen, false)

	for run := range runs {
		rng := rand.New(rand.NewPCG(seed, uint64(run)))
		id := int32(9 + run)
		gate := netip.MustParseAddrPort(newNGBackend(t, false).addr)
		*sas = append(*sas, *plan.NewSet(v1alpha1.BlockEntry{KamailioSetID: id,
			GateIngress: v1alpha1.ListenerSpec{BindIP: gate.Addr().String(), Port: int32(gate.Port())}}))
		done := make(chan error, 1)
		tries := 0
		go func() {
			time.Sleep(pause(rng, 50*time.Millisecond)) //nolint:forbidigo // the run's random timing
			// Kamailio refuses a reload within about 10 s of the last, and
			// Run applies the set again at its next tick.
			end := time.Now().Add(20 * time.Second)
			for {
				tries++
				err := e.Apply(t.Context(), id)
				if err == nil || time.Now().After(end) {
					done <- err
					return
				}
				time.Sleep(time.Second) //nolint:forbidigo // Run's tick
			}
		}()
		var applied error
		calls := 0
		var refused string // the call whose offer did not come
		var sent time.Time
		// Each INVITE holds a transaction for 30 s, as the callee never
		// answers: a call each 50 to 100 ms keeps them few.
		crng := rand.New(rand.NewPCG(seed, uint64(runs+run)))
		for finished := false; !finished; calls++ {
			select {
			case applied = <-done:
				finished = true
			default:
			}
			call, at := fmt.Sprintf("plan-%d-%d", run, calls), time.Now()
			d, ok := offerAfter(k, uac, b, call, callee)
			if !ok && refused == "" {
				refused, sent = call, at
				continue
			}
			if !ok || d > time.Second {
				t.Errorf("seed %d run %d: offer %d on set 7 after %v, %t; want within 1 s", seed, run, calls, d, ok)
				if !finished {
					applied = <-done
				}
				break
			}
			time.Sleep(50*time.Millisecond + pause(crng, 50*time.Millisecond)) //nolint:forbidigo // the run's random timing
		}
		if refused != "" && (sent.After(ctl.to) || sent.Add(time.Second).Before(ctl.from)) {
			t.Errorf("seed %d run %d: no offer of %s, sent at %v, on set 7; the reload ran from %v to %v", seed, run, refused, sent, ctl.from, ctl.to)
		}
		// add-block waits for this status.
		if s := (*sas)[run+1].Status; applied != nil || s.Revision != 1 || s.ReadBack != "Matched" {
			t.Errorf("seed %d run %d: Apply of set %d %v; status %+v, want revision 1 read back Matched", seed, run, id, applied, s)
		}
		if n, err := c.Call(t.Context(), "rtpengine.show", "all"); err != nil || len(n) != run+2 {
			t.Errorf("seed %d run %d: rtpengine.show all has %d members, %v; want %d", seed, run, len(n), err, run+2)
		}
		if got := rpcStructs(k.kamcmd("htable.get", "cand", "s:sets")); len(got) != 1 || got[0]["value"] != "7" {
			t.Errorf("seed %d run %d: cand sets %v, want 7 alone", seed, run, got)
		}
		errs := k.logErrors(&seen, run == runs-1)
		// Kamailio logs a refused offer in these two lines.
		if refused != "" && len(errs) == 2 && strings.HasSuffix(errs[0], "callid="+refused+"\n") &&
			strings.Contains(errs[0], "failed to select new") && strings.Contains(errs[1], "no available proxies") {
			errs, refused = nil, ""
			lost++
		}
		if len(errs) > 0 || refused != "" {
			t.Errorf("seed %d run %d: kamailio logged %q, refused %q", seed, run, errs, refused)
		}
		if t.Failed() {
			break
		}
		t.Logf("run %d: %d calls while set %d was added in %d tries", run, calls, id, tries)
	}
	t.Logf("%d of %d reloads refused an offer", lost, runs)
}
