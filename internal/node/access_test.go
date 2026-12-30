//go:build linux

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

package node

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/internal/nftcount"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/state"
)

// The node names the counters of the access rules that no rule uses, at
// once when they change and once an hour while they stay the same.
func TestReportAccess(t *testing.T) {
	tn := newTestNode(t)
	now := time.Hour
	tn.Boottime = func() int64 { return int64(now) }
	errs := map[string]error{}
	var read []string
	tn.Access = func(_ context.Context, counter string) error {
		read = append(read, counter)
		return errs[counter]
	}
	gate := nftcount.GateCounter(testBlock)
	all := []string{gate, nftcount.BackendRelay, nftcount.BackendSyn, nftcount.BackendListener}
	for _, step := range []struct {
		name   string
		after  time.Duration
		errs   map[string]error
		gauge  float64
		events []string // the counters each new Event names
	}{
		{"all there", 0, nil, 0, nil},
		{"read less than a minute ago", 59 * time.Second, map[string]error{gate: nftcount.ErrNotFound}, 0, nil},
		{"no gate counter", time.Second, map[string]error{gate: nftcount.ErrNotFound}, 1, []string{gate}},
		{"the same", time.Minute, map[string]error{gate: nftcount.ErrNotFound}, 1, nil},
		{"an unused one too", time.Minute, map[string]error{gate: nftcount.ErrNotFound, nftcount.BackendSyn: nftcount.ErrUnreferenced}, 2,
			[]string{gate + ", " + nftcount.BackendSyn}},
		{"an hour later", time.Hour, map[string]error{gate: nftcount.ErrNotFound, nftcount.BackendSyn: nftcount.ErrUnreferenced}, 2,
			[]string{gate + ", " + nftcount.BackendSyn}},
		{"loaded", time.Minute, nil, 0, nil},
	} {
		now += step.after
		errs, read = step.errs, nil
		// Events of one subject go once a minute by the wall clock.
		tn.kube = fake.NewClientset()
		tn.kubeEvents = publish.NewNodeEvents(tn.kube.CoreV1(), tn.NodeName)
		if err := tn.reportAccess(t.Context()); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if read != nil && !slices.Equal(read, all) {
			t.Errorf("%s: read %q, want %q", step.name, read, all)
		}
		if got := testutil.ToFloat64(metrics.MissingAccessRules); got != step.gauge {
			t.Errorf("%s: gauge %v, want %v", step.name, got, step.gauge)
		}
		got := tn.nodeEvents(t, "AccessRulesMissing")
		if len(got) != len(step.events) || len(got) == 1 && !strings.Contains(got[0], "counters "+step.events[0]+":") {
			t.Errorf("%s: Events %q, want one for each of %q", step.name, got, step.events)
		}
	}

	// A counter that cannot be read is not reported missing.
	now += time.Minute
	errs = map[string]error{nftcount.BackendRelay: errors.New("netlink")}
	if err := tn.reportAccess(t.Context()); !errors.Is(err, errs[nftcount.BackendRelay]) || testutil.ToFloat64(metrics.MissingAccessRules) != 0 {
		t.Errorf("counter not read: %v, want %v and nothing missing", err, errs[nftcount.BackendRelay])
	}

	// A node whose blocks are all retired needs no rules.
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		return tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
			b.State, b.RetiredFrom, b.RetiredClean = "Retired", "Available", true
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	now, read = now+time.Minute, nil
	if err := tn.reportAccess(t.Context()); err != nil || read != nil {
		t.Errorf("block Retired: read %q, %v, want none", read, err)
	}
}

// An Event that failed is not sent once the rules are there.
func TestReportAccessLoadedLate(t *testing.T) {
	tn := newTestNode(t)
	now := time.Hour
	tn.Boottime = func() int64 { return int64(now) }
	missing := nftcount.ErrNotFound
	tn.Access = func(context.Context, string) error { return missing }
	down := true
	tn.kube = fake.NewClientset()
	tn.kube.PrependReactor("create", "events", func(ktesting.Action) (bool, runtime.Object, error) {
		return down, nil, errors.New("API down")
	})
	tn.kubeEvents = publish.NewNodeEvents(tn.kube.CoreV1(), tn.NodeName)
	for range 2 {
		if err := tn.reportAccess(t.Context()); err != nil {
			t.Fatal(err)
		}
		missing, now = nil, now+time.Minute
	}
	down = false
	tn.kubeEvents.Resend(t.Context())
	if got := tn.nodeEvents(t, "AccessRulesMissing"); len(got) != 0 {
		t.Errorf("Events %q after the rules were loaded, want none", got)
	}
}
