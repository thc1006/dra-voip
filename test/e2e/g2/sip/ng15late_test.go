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

package sip

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
)

func TestNG15Late(t *testing.T) {
	t.Parallel()
	good, queries, relay := m19Run(t)
	// Kamailio sends the first rollback again after a second, and then gets
	// the reply.
	first := good.Bridge[slices.IndexFunc(good.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })]
	run := func(after time.Duration, reply string) Run {
		r := good
		again, got := first, first
		again.At = first.At.Add(time.Second)
		got.At, got.Src, got.Dst, got.Payload = first.At.Add(after), first.Dst, first.Src, []byte(reply)
		r.Bridge = append(slices.Clone(good.Bridge), again, got)
		r.BridgeStats.Frames += 2
		r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
		slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		return r
	}
	const ok = "q0 d6:result2:oke"
	noReply := run(time.Second, ok)
	drop(&noReply, func(u capture.UDP) bool { return string(u.Payload) == ok })
	cut := noReply
	cut.BridgeStderr = ""
	none := good
	drop(&none, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
	late := relay
	id, _, _ := strings.Cut(relay.Log[strings.Index(relay.Log, "request=")+len("request="):], " ")
	late.Log += fmt.Sprintf("time=2026-12-12T12:56:01.000Z level=WARN msg=\"NG reply after the deadline, recorded\" request=%s\n", id)
	for _, tc := range []struct {
		name string
		run  Run
		log  RelayLog
		want string
	}{
		{"late", run(1100*time.Millisecond, ok), late, "holds"},
		{"not late", run(5*time.Millisecond, ok), relay, "void"},
		{"in time beside the log", run(gateDeadline-time.Millisecond, ok), late, "fail"},
		{"an error", run(1100*time.Millisecond, "q0 d6:result5:errore"), late, "fail"},
		{"no reply", noReply, late, "fail"},
		{"no reply in a cut capture", cut, late, "void"},
		{"no rollback", none, late, "void"},
	} {
		obs, _ := NG15Late(tc.run, queries, tc.log)
		if last := obs[len(obs)-1]; last.Kind != "ng15-late" || string(last.Result) != tc.want {
			t.Errorf("%s: %+v, want ng15-late %s", tc.name, last, tc.want)
		}
	}
	if obs, _ := NG15Late(run(1100*time.Millisecond, ok), queries, late); resultsOf(obs) != strings.Repeat("holds ", 7)+"holds" {
		t.Errorf("late: %s, want M19's rows to hold too", kinds(obs))
	}
}
