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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

func TestNG15Race(t *testing.T) {
	t.Parallel()
	good, queries, relay := m19Run(t)
	id := queries[0].CallID
	first := good.Bridge[slices.IndexFunc(good.Bridge, func(u capture.UDP) bool { return bytes.Contains(u.Payload, []byte(rollbackCall)) })]
	const tag = "tb"
	ms := func(n int) time.Time { return first.At.Add(time.Duration(n) * time.Millisecond) }
	// ua-b's re-INVITE comes at ms after the rollback, which follows ua-b's
	// refusal by 10 ms and whose reply takes 300 ms, and ends with status.
	run := func(at int, status string) Run {
		r := good
		invite := sipDatagram(0, uaBSIP, kamSIP, "INVITE sip:ua-a@10.77.0.21:5060 SIP/2.0", "1 INVITE", "")
		final := sipDatagram(0, kamSIP, uaBSIP, "SIP/2.0 "+status, "1 INVITE", "")
		for _, u := range []*capture.UDP{&invite, &final} {
			u.Payload = bytes.Replace(u.Payload, []byte("m13"), []byte(id), 1)
			u.Payload = []byte(strings.NewReplacer("tag=fa", "tag=tb", "tag=tb", "tag=fa").Replace(string(u.Payload)))
		}
		invite.At, final.At = ms(at), ms(at+400)
		reply := capture.UDP{At: ms(300), Src: first.Dst, Dst: first.Src, Payload: []byte("q0 d6:result2:oke")}
		r.Bridge = append(slices.Clone(good.Bridge), invite, final, reply)
		r.BridgeStats.Frames += 3
		r.BridgeStderr = tcpdumpStderr(r.BridgeStats.Frames, r.BridgeStats.Frames, 0)
		slices.SortStableFunc(r.Bridge, func(x, y capture.UDP) int { return x.At.Compare(y.At) })
		return r
	}
	noFinal := run(5, "200 OK")
	drop(&noFinal, func(u capture.UDP) bool { return u.At.Equal(ms(405)) })
	noFirst := run(5, "200 OK")
	drop(&noFirst, func(u capture.UDP) bool { return u.Src == uaBSIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 488")) })
	noRefusal := run(5, "200 OK")
	drop(&noRefusal, func(u capture.UDP) bool { return u.Src == uaBSIP && bytes.HasPrefix(u.Payload, []byte("SIP/2.0 4")) })
	cut := noFinal
	cut.BridgeStderr = ""
	// sent has RTPengine get the commands at their ms after the rollback.
	type cmd struct {
		at        int
		name, tag string
	}
	sent := func(cmds ...cmd) []ngstream.Direction {
		var d ngstream.Direction
		for _, c := range cmds {
			d.Messages = append(d.Messages, ngstream.Message{At: ms(c.at), Value: map[string]any{"command": c.name, "call-id": id, "from-tag": c.tag}})
		}
		return []ngstream.Direction{d}
	}
	rollback, offer, answer := cmd{1, "rollback", "fa"}, cmd{301, "offer", tag}, cmd{310, "answer", tag}
	backend := sent(rollback, offer, answer)
	for _, tc := range []struct {
		name    string
		run     Run
		backend []ngstream.Direction
		err     error
		want    string
	}{
		{"after the rollback", run(5, "200 OK"), backend, nil, "holds"},
		{"offered again", run(5, "200 OK"), sent(cmd{0, "offer", tag}, rollback, offer, answer), nil, "holds"},
		{"undone", run(5, "200 OK"), sent(cmd{0, "offer", tag}, rollback, answer), nil, "fail"},
		{"undone, a cut capture", run(5, "200 OK"), sent(cmd{0, "offer", tag}, rollback, answer), errors.New("cut"), "fail"},
		{"not offered", run(5, "200 OK"), sent(cmd{0, "offer", "fa"}, rollback, answer), nil, "fail"},
		{"not answered", run(5, "200 OK"), sent(rollback, offer), nil, "fail"},
		{"answered only before", run(5, "200 OK"), sent(cmd{-10000, "answer", tag}, rollback, offer), nil, "fail"},
		{"ua-a's next offer", run(5, "200 OK"), sent(rollback, offer, answer, cmd{10000, "offer", "fa"}), nil, "holds"},
		{"not answered, a cut capture", run(5, "200 OK"), sent(rollback, offer), errors.New("cut"), "void"},
		{"refused", run(5, "500 Media Relay Failed"), backend, nil, "fail"},
		{"no final response", noFinal, backend, nil, "fail"},
		{"no final response in a cut bridge capture", cut, backend, nil, "void"},
		{"after the reply", run(301, "200 OK"), backend, nil, "void"},
		{"before the rollback", run(-5, "200 OK"), backend, nil, "holds"},
		{"before the rollback, undone", run(-5, "200 OK"), sent(cmd{0, "offer", tag}, rollback, answer), nil, "fail"},
		{"before the refusal", run(-15, "200 OK"), backend, nil, "void"},
		{"no refusal in the capture", noRefusal, backend, nil, "void"},
		{"no refusal in the capture, undone", noRefusal, sent(cmd{0, "offer", tag}, rollback, answer), nil, "fail"},
		{"the first refusal not in the capture", noFirst, backend, nil, "void"},
		{"the first refusal not in the capture, undone", noFirst, sent(cmd{0, "offer", tag}, rollback, answer), nil, "fail"},
		{"no re-INVITE of ua-b", good, backend, nil, "void"},
	} {
		obs, _ := NG15Race(tc.run, queries, relay, tc.backend, tc.err)
		if last := obs[len(obs)-1]; last.Kind != "ng15-race" || string(last.Result) != tc.want {
			t.Errorf("%s: %+v, want ng15-race %s", tc.name, last, tc.want)
		}
	}
	noReply := run(5, "200 OK")
	drop(&noReply, func(u capture.UDP) bool { return u.At.Equal(ms(300)) })
	if obs, _ := NG15Race(noReply, queries, relay, backend, nil); !strings.Contains(fmt.Sprint(obs[len(obs)-1]), "the gate sent no reply") {
		t.Errorf("no reply to the rollback: %+v, want it named", obs[len(obs)-1])
	}
	if obs, _ := NG15Race(run(5, "200 OK"), queries, relay, backend, nil); resultsOf(obs) != strings.Repeat("holds ", 7)+"holds" {
		t.Errorf("after the rollback: %s, want M19's rows to hold too", kinds(obs))
	}
}
