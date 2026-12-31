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
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestM19Held(t *testing.T) {
	t.Parallel()
	good, queries, relay := m19Run(t)
	at, _, _ := established(good.onBridge(queries[0].CallID))
	hangup := at.Add(m13Length)
	// lose drops ua-a's packets sent from d after the 200 on, n of them.
	lose := func(r *Run, d time.Duration, n int) {
		i := slices.IndexFunc(r.B.In, func(p Packet) bool { return p.At.After(at.Add(d)) })
		r.B.In = slices.Delete(slices.Clone(r.B.In), i, i+n)
	}
	const held = "holds holds holds holds holds holds holds holds"
	for _, tc := range []struct {
		name string
		edit func(r *Run, l *RelayLog, hangup *time.Time)
		want string // m19-held-sip, -ng, -media, -query, -block, -gate, -image and -loss
		why  string
	}{
		{"held to the end", func(*Run, *RelayLog, *time.Time) {}, held, ""},
		{"held for no whole number of seconds", func(_ *Run, _ *RelayLog, hangup *time.Time) { *hangup = hangup.Add(-300 * time.Millisecond) }, held, ""},
		{"no hangup", func(_ *Run, _ *RelayLog, hangup *time.Time) { *hangup = time.Time{} }, held, ""},
		{"a BYE 5 s before the hangup", func(_ *Run, _ *RelayLog, hangup *time.Time) { *hangup = hangup.Add(5 * time.Second) },
			"fail holds fail holds holds holds holds holds", "ua-a: the BYE at"},
		{"one packet lost", func(r *Run, _ *RelayLog, _ *time.Time) { lose(r, 5*time.Second, 1) },
			"holds holds holds holds holds holds holds fail", "ua-b did not get 1 of the "},
		{"one packet lost 2 s before a re-INVITE", func(r *Run, _ *RelayLog, _ *time.Time) { lose(r, 8*time.Second, 1) },
			"holds holds holds holds holds holds holds fail", "ua-b did not get 1 of the "},
		{"one packet lost 2.5 s after a re-INVITE", func(r *Run, _ *RelayLog, _ *time.Time) { lose(r, 12500*time.Millisecond, 1) },
			"holds holds holds holds holds holds holds fail", "ua-b did not get 1 of the "},
		{"one packet to ua-a lost", func(r *Run, _ *RelayLog, _ *time.Time) {
			i := slices.IndexFunc(r.A.In, func(p Packet) bool { return p.At.After(at.Add(5 * time.Second)) })
			r.A.In = slices.Delete(slices.Clone(r.A.In), i, i+1)
		}, "holds holds holds holds holds holds holds fail", "ua-a did not get 1 of the "},
		{"two packets lost in a re-INVITE", func(r *Run, _ *RelayLog, _ *time.Time) { lose(r, 10*time.Second, 2) }, held, ""},
		{"one packet lost, ua-b exits with 1", func(r *Run, _ *RelayLog, _ *time.Time) {
			lose(r, 5*time.Second, 1)
			r.B.Exit = "1"
		}, "void holds holds holds holds holds holds void", `ua-b's sipua exited with "1"`},
		{"one packet lost, ua-b's sent ones not read", func(r *Run, _ *RelayLog, _ *time.Time) {
			lose(r, 5*time.Second, 1)
			r.Unread = map[string]string{"ua-b/out/rtp-out.tsv": "line 9: broken"}
		}, "holds holds void holds holds holds holds fail", "ua-b/out/rtp-out.tsv: line 9: broken"},
		{"nothing sent", func(r *Run, _ *RelayLog, _ *time.Time) { r.A.Out = nil },
			"holds holds void holds holds holds holds void", "ua-a logged no packet to judge"},
		{"nothing to roll back", func(_ *Run, l *RelayLog, _ *time.Time) { l.Log = m19Log(queries[0].CallID, "1", "0") },
			"holds holds holds holds holds fail holds holds", "RTPengine replied rolled-back 0"},
		{"RTPengine 26.0", func(_ *Run, l *RelayLog, _ *time.Time) { l.Image = "localhost/dra-voip/rtpengine@sha256:ee" },
			"holds void holds holds holds void void holds", "not RTPengine 26.3"},
		{"RTPengine 26.0, a BYE 5 s before the hangup", func(_ *Run, l *RelayLog, hangup *time.Time) {
			l.Image, *hangup = "localhost/dra-voip/rtpengine@sha256:ee", hangup.Add(5*time.Second)
		}, "fail void fail holds holds void void holds", "ua-a: the BYE at"},
		{"ua-b stopped 8 s before the hangup", func(r *Run, _ *RelayLog, hangup *time.Time) {
			r.B.Stopped, *hangup = at.Add(m13Length+2*time.Second), hangup.Add(10*time.Second)
		}, "fail holds void holds holds void holds void", "the driver stopped ua-b"},
	} {
		r, l, end := good, relay, hangup
		r.Bridge = slices.Clone(good.Bridge)
		tc.edit(&r, &l, &end)
		obs, _ := M19Held(r, queries, l, end)
		if resultsOf(obs) != tc.want || !strings.Contains(fmt.Sprint(obs), tc.why) {
			t.Errorf("%s: M19Held %s, want %s for %q: %q", tc.name, resultsOf(obs), tc.want, tc.why, obs)
		}
		if got := kinds(obs); !strings.HasPrefix(got, "m19-held-sip") {
			t.Errorf("%s: rows %s, want those of m19-held", tc.name, got)
		}
	}
	// Without a common clock the re-INVITEs cannot be placed in ua-b's log.
	r := good
	lose(&r, 5*time.Second, 1)
	r.Unread = map[string]string{"clock/probe-ua-1.txt": "missing or empty"}
	if fails, voids := r.lossless(m13Length - time.Second); len(fails) > 0 || !strings.Contains(fmt.Sprint(voids), "clock/probe-ua-1.txt") {
		t.Errorf("lossless without clocks: fails %q, voids %q; want only the clock's void", fails, voids)
	}
}
