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

package soak

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// drains checks that each relay ended by a drain that waited for its
// calls: its journal was sealed with no call open, after the end of every
// call that it carried, before its block went to Cleaning.
func drains(dir string, f *findings) {
	watch, err := os.ReadFile(filepath.Join(dir, "epochs-watch.json"))
	epochs, werr := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json"))
	if err := errors.Join(err, werr); err != nil {
		f.voidf("%v", err)
	}
	last := map[string]v1alpha1.RelayEpoch{}
	for _, re := range epochs {
		last[re.Name] = re
	}
	if len(last) == 0 {
		f.voidf("the watch has no RelayEpoch")
	}
	records := nodeRecords(dir, f)
	whole := recorded(dir, records, f)
	hungUp := byes(dir)
	for _, re := range last {
		uid := re.Spec.ClaimUID
		if n := re.Status.Node; n.Phase == "Ended" && n.EndReason != "PlannedEnd" {
			f.failf("the relay of claim %s ended with %s", uid, n.EndReason)
		}
		log, err := os.ReadFile(filepath.Join(dir, "relays", uid+".log"))
		if err != nil {
			f.voidf("%v", err)
		}
		file := filepath.Join(dir, "relays", uid+".journal")
		seal, err := journal.Sealed(file)
		if err != nil {
			f.voidf("the journal of claim %s: %v", uid, err)
		}
		if open, err := journal.OpenCalls(file); err == nil && seal.Kind == journal.Seal && len(open) > 0 {
			f.failf("the relay of claim %s sealed its journal with calls %q open", uid, open)
		}
		var record []events.Event
		if whole[re.Name] {
			record = records[re.Spec.Node].events
		}
		fail, void := g2.Ordered(re, seal, log, record, watch)
		if fail != nil {
			f.failf("claim %s: %v", uid, fail)
		}
		if void != nil {
			f.voidf("claim %s: %v", uid, void)
		}
		calls, _ := journal.Records(file) // Sealed returns its error
		at := drainedAt(log, re.Spec.Epoch)
		for id := range carried(calls) {
			if end, ok := hungUp[id]; ok && !at.IsZero() && at.Before(end) {
				f.failf("the relay of claim %s reported its drain complete at %s, before call %s ended at %s",
					uid, at.UTC().Format(time.RFC3339Nano), id, end.UTC().Format(time.RFC3339Nano))
			}
		}
	}
}

// drainedAt is when the relay of epoch logged that its drain was complete.
func drainedAt(log []byte, epoch string) time.Time {
	for line := range bytes.Lines(log) {
		if m := g2.DrainedLine.FindSubmatch(bytes.TrimSpace(line)); m != nil && string(m[2]) == epoch {
			at, _ := time.Parse(time.RFC3339Nano, string(m[1]))
			return at
		}
	}
	return time.Time{}
}

// quarantines checks that a block was quarantined only after a restart of
// Kamailio that came after its relay, which docs/operations.md describes.
func quarantines(dir string, f *findings) {
	qs, err := g2.ReadQuarantines(dir)
	rounds, rerr := readLines[round](dir, "rounds.jsonl")
	epochs, werr := g1.Watched[v1alpha1.RelayEpoch](filepath.Join(dir, "epochs-watch.json"))
	if err := errors.Join(err, rerr, werr); err != nil {
		f.voidf("%v", err)
	}
	created := map[string]time.Time{}
	for _, re := range epochs {
		created[re.Spec.Epoch] = re.CreationTimestamp.Time
	}
	for _, q := range qs {
		observed, _ := time.Parse(time.RFC3339Nano, q.Spec.ObservedAt) // zero, and so before each round, on an error
		restarted := slices.ContainsFunc(rounds, func(r round) bool {
			return r.Fault == "kamailio-restart" && !observed.Before(r.Start) && slices.ContainsFunc(q.Spec.Epochs, func(e string) bool {
				at, ok := created[e]
				return ok && at.Before(r.Struck)
			})
		})
		if q.Spec.Reason != "KamailioDistrusted" || !restarted {
			f.failf("block %s of %s went from %s to Quarantined for %s at %s", q.Spec.Block, q.Spec.Node, q.Spec.BlockState, q.Spec.Reason, q.Spec.ObservedAt)
		}
	}
}

// byes returns when each answered call of dir ended, by Call-ID: when its
// caller sent the BYE.
func byes(dir string) map[string]time.Time {
	out := map[string]time.Time{}
	logs, _ := filepath.Glob(filepath.Join(dir, "calls", "*", "*", "out", "pjsua.log"))
	for _, file := range logs {
		log, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		fi, err := os.Stat(file)
		if err != nil {
			continue
		}
		id, status, _ := final(log)
		if at, err := g2.SentAt(log, fi.ModTime(), "BYE"); err == nil && status == 200 {
			out[id] = at
		}
	}
	return out
}
