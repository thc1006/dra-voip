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
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// ng15ResendRun returns M19's run in which the gate answers each rollback
// after 5 ms, and again when a tool on Kamailio's host sends both once more
// 27 s after t0, and what RTPengine got.
func ng15ResendRun(t *testing.T) (Run, []Query, RelayLog, []ngstream.Direction) {
	t.Helper()
	r, queries, relay := m19Run(t)
	tool := netip.AddrPortFrom(kamNG.Addr(), 40000)
	t0, _, _ := established(r.A.SIP)
	var more []capture.UDP
	sent := ngstream.Direction{}
	for _, u := range r.Bridge {
		if !bytes.Contains(u.Payload, []byte(rollbackCall)) {
			continue
		}
		cookie, _, _ := bytes.Cut(u.Payload, []byte(" "))
		reply := append(slices.Clone(cookie), " d6:result2:oke"...)
		at := t0.Add(27 * time.Second)
		more = append(more, capture.UDP{At: u.At.Add(5 * time.Millisecond), Src: u.Dst, Dst: u.Src, Payload: reply},
			capture.UDP{At: at, Src: tool, Dst: u.Dst, Payload: u.Payload},
			capture.UDP{At: at.Add(time.Millisecond), Src: u.Dst, Dst: tool, Payload: reply})
		sent.Messages = append(sent.Messages, ngstream.Message{At: u.At, Value: map[string]any{"command": "rollback", "call-id": queries[0].CallID}})
	}
	r.Bridge = append(r.Bridge, more...)
	r.BridgeStats.Frames += len(more)
	r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
	slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
	return r, queries, relay, []ngstream.Direction{sent}
}

func TestNG15Resend(t *testing.T) {
	t.Parallel()
	good, queries, relay, backend := ng15ResendRun(t)
	fromTool := func(u capture.UDP) bool { return u.Src.Port() == 40000 }
	toTool := func(u capture.UDP) bool { return u.Dst.Port() == 40000 }
	// edit changes the datagrams that are is.
	edit := func(is func(capture.UDP) bool, change func(*capture.UDP)) func(*Run) {
		return func(r *Run) {
			for i := range r.Bridge {
				if is(r.Bridge[i]) {
					change(&r.Bridge[i])
				}
			}
			slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		}
	}
	moved := func(d time.Duration) func(*capture.UDP) {
		return func(u *capture.UDP) { u.At = u.At.Add(d) }
	}
	twice := []ngstream.Direction{{Messages: slices.Repeat(backend[0].Messages, 2)}}
	once := []ngstream.Direction{{Messages: backend[0].Messages[:1]}}
	cut := errors.New("cut")
	for _, tc := range []struct {
		name    string
		edit    func(*Run)
		backend []ngstream.Direction
		err     error
		want    string
	}{
		{"the same reply", func(*Run) {}, backend, nil, "holds"},
		{"another reply", edit(toTool, func(u *capture.UDP) { u.Payload = bytes.Replace(u.Payload, []byte("2:ok"), []byte("5:error"), 1) }), backend, nil, "fail"},
		{"another reply in a cut backend capture", edit(toTool, func(u *capture.UDP) { u.Payload = append(slices.Clone(u.Payload), 'x') }), backend, cut, "fail"},
		{"no reply", func(r *Run) { drop(r, toTool) }, backend, nil, "fail"},
		{"no reply in a cut capture", func(r *Run) { drop(r, toTool); r.BridgeStderr = "" }, backend, nil, "void"},
		{"not sent again", func(r *Run) { drop(r, fromTool) }, backend, nil, "void"},
		{"other content", edit(fromTool, func(u *capture.UDP) { u.Payload = append(slices.Clone(u.Payload[:len(u.Payload)-1]), "1:x1:ye"...) }), backend, nil, "void"},
		{"sent again before the reply", edit(fromTool, moved(-17*time.Second)), backend, nil, "void"},
		{"sent again after the BYE", edit(func(u capture.UDP) bool { return fromTool(u) || toTool(u) }, moved(5*time.Second)), backend, nil, "void"},
		{"twice at RTPengine", func(*Run) {}, twice, nil, "fail"},
		{"twice in a cut capture of it", func(*Run) {}, twice, cut, "fail"},
		{"once for both at RTPengine", func(*Run) {}, once, nil, "fail"},
		{"once in a cut capture of it", func(*Run) {}, once, cut, "void"},
		{"no rollback", func(r *Run) {
			drop(r, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })
		}, backend, nil, "void"},
	} {
		r := good
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r)
		obs, _ := NG15Resend(r, queries, relay, tc.backend, tc.err)
		if last := obs[len(obs)-1]; last.Kind != "ng15-resend" || string(last.Result) != tc.want {
			t.Errorf("%s: %+v, want ng15-resend %s", tc.name, last, tc.want)
		}
	}
	if obs, _ := NG15Resend(good, queries, relay, backend, nil); resultsOf(obs) != strings.Repeat("holds ", 7)+"holds" {
		t.Errorf("rollbacks sent again: %s, want M19's rows to hold too", kinds(obs))
	}
}
