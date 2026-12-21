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

package load

import (
	"maps"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
)

func TestOffers(t *testing.T) {
	offer := func(id, call string) journal.Record {
		return journal.Record{Kind: journal.Request, ID: id, CallID: call}
	}
	reply := func(id, call, result string) journal.Record {
		return journal.Record{Kind: journal.Reply, ID: id, CallID: call, Result: result}
	}
	records := []journal.Record{
		offer("1", "r-load-1@a"), reply("1", "r-load-1@a", "ok"),
		offer("2", "r-load-2@a"), reply("2", "r-load-2@a", "error"),
		offer("3", "r-load-3@a"), {Kind: journal.Unknown, ID: "3", CallID: "r-load-3@a"},
		offer("4", "pjsua-call"), reply("4", "pjsua-call", "ok"),
		offer("5", "r-load-4@a"), reply("5", "r-load-4@a", "ok"),
		offer("6", "r-load-1@a"), reply("6", "r-load-1@a", "ok"),
	}
	line := func(at, call string) string {
		return "[" + at + "] INFO: [" + call + "]: [control] Received command 'offer' from 127.0.0.1:35548\n"
	}
	// An answer of call 4 in an earlier second must not count as its offer.
	log := "[100.2] INFO: [r-load-4@a]: [control] Received command 'answer' from 127.0.0.1:35548\n" + line("100.9", "r-load-1@a") + line("101.0", "r-load-1@a") + line("100.5", "r-load-2@a") +
		line("101.2", "pjsua-call") + line("101.3", "r-load-4@a/branch") +
		"[101.4] NOTICE: [r-load-4@a]: [core] Creating new call\n"
	got, err := Offers(records, log, "r-load-")
	if want := map[int64]int{100: 1, 101: 1}; err != nil || !maps.Equal(got, want) {
		t.Errorf("Offers = %v, %v; want %v", got, err, want)
	}
	_, err = Offers(records, strings.ReplaceAll(log, "r-load-4@a/branch", "x"), "r-load-")
	if want := "no offer of call r-load-4@a"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("without call 4's offer line: error %v, want one with %q", err, want)
	}
}
