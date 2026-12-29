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

package judge_test

import (
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// relayed returns the legs of a to b through the relay, three packets with
// the payloads 1, 2 and 3 on both.
func relayed() []rtp.Leg {
	in := leg("10.77.10.21:4000", "10.77.10.11:20144", 7, 100, 3, 0, none)
	out := leg("10.77.10.11:20170", "10.77.10.22:4000", 7, 100, 3, 0, none)
	for k := range 3 {
		in.Packets[k].Payload = []byte{byte(k + 1)}
		out.Packets[k].Payload = []byte{byte(k + 1)}
	}
	return []rtp.Leg{in, out}
}

func pcmu() judge.Query {
	return judge.Query{At: sec(5), Medias: []judge.QueryMedia{
		{Codec: "PCMU/8000", Flags: []string{"initialized", "send", "recv"}},
		{Codec: "PCMU/8000", Flags: []string{"initialized", "send", "recv"}},
	}}
}

// After a change to PCMA the query must name PCMA for each media.
func TestTranscodingAfterCodecChange(t *testing.T) {
	q := pcmu()
	q.Medias[0].Codec = judge.PCMA
	for _, want := range []judge.Result{judge.Fail, judge.Holds} {
		if j := judge.Transcoding(call, relayed(), "bridge", relayA, bRTP, judge.PCMA, q, "", ""); j.Result != want {
			t.Errorf("medias %v: %s for %v, want %s", q.Medias, j.Result, j.Reasons, want)
		}
		q.Medias[1].Codec = judge.PCMA
	}
}

func TestTranscoding(t *testing.T) {
	for _, tc := range []struct {
		name   string
		edit   func(legs []rtp.Leg, q *judge.Query)
		result judge.Result
		why    []string
	}{
		{"none", func([]rtp.Leg, *judge.Query) {}, judge.Holds, nil},
		{"a payload byte differs", func(l []rtp.Leg, _ *judge.Query) { l[1].Packets[1].Payload = []byte{9} }, judge.Fail, []string{"payload"}},
		{"two payloads differ", func(l []rtp.Leg, _ *judge.Query) {
			l[1].Packets[0].Payload, l[1].Packets[2].Payload = []byte{9}, []byte{9}
		}, judge.Fail, []string{"sequence number 100 "}},
		{"another codec", func(_ []rtp.Leg, q *judge.Query) { q.Medias[1].Codec = "PCMA/8000" }, judge.Fail, []string{"codec"}},
		{"transcoding flag", func(_ []rtp.Leg, q *judge.Query) { q.Medias[0].Flags = append(q.Medias[0].Flags, "transcoding") },
			judge.Fail, []string{"flags"}},
		{"all three", func(l []rtp.Leg, q *judge.Query) {
			l[1].Packets[0].Payload = []byte{9}
			q.Medias[0].Codec = "opus/48000"
			q.Medias[0].Flags = []string{"transcoding"}
		}, judge.Fail, []string{"payload", "codec", "flags"}},
		// Packets the relay renumbered pair with nothing, so show nothing.
		{"unpaired payloads", func(l []rtp.Leg, _ *judge.Query) { l[1].Packets[2].Seq, l[1].Packets[2].Payload = 500, []byte{9} },
			judge.Holds, nil},
		{"no reply", func(_ []rtp.Leg, q *judge.Query) { *q = judge.Query{} }, judge.Void, []string{"observation-requirement/ng-query"}},
		{"a reply without media", func(_ []rtp.Leg, q *judge.Query) { q.Medias = nil }, judge.Void, []string{"observation-requirement/ng-query"}},
		{"no reply and a payload differs", func(l []rtp.Leg, q *judge.Query) {
			*q = judge.Query{}
			l[1].Packets[1].Payload = []byte{9}
		}, judge.Fail, []string{"payload"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legs, q := relayed(), pcmu()
			tc.edit(legs, &q)
			j := judge.Transcoding(call, legs, "bridge", relayA, bRTP, judge.PCMU, q, "capture/bridge.pcap", "ng/query.json")
			if j.Kind != judge.NoTranscoding || j.Result != tc.result || len(j.Reasons) != len(tc.why) {
				t.Fatalf("judgment %+v, want %s for %v", j, tc.result, tc.why)
			}
			for i, w := range tc.why {
				if !strings.Contains(j.Reasons[i], w) {
					t.Errorf("reason %q, want %q", j.Reasons[i], w)
				}
			}
			if j.Evidence[0] != "capture/bridge.pcap" || j.Evidence[1] != "ng/query.json" {
				t.Errorf("evidence %v, want capture/bridge.pcap and ng/query.json", j.Evidence)
			}
			if tc.result == judge.Fail && (j.EvidenceFrom.IsZero() || j.EvidenceTo.Before(j.EvidenceFrom)) {
				t.Errorf("evidence from %v to %v, want a span that is set", j.EvidenceFrom, j.EvidenceTo)
			}
		})
	}
}
