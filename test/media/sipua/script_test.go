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

package sipua

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadScript(t *testing.T) {
	got, err := ReadScript(strings.NewReader(`[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22", "callid": "call-7"},
		{"id": "hold", "file": "/run/x04/hold", "timeout": "10m", "action": "reinvite", "dir": "inactive"},
		{"id": "refused", "action": "reinvite", "dir": "sendonly", "code": 488},
		{"id": "refuse", "action": "refuse", "code": 491, "delay": "2s"},
		{"id": "pcma", "action": "reinvite", "dir": "sendrecv", "payload": 8, "video": 4002},
		{"id": "end", "action": "bye"}]`))
	want := []Step{{ID: "call", Action: "invite", To: "sip:ua-b@10.77.0.22", CallID: "call-7"},
		{ID: "hold", File: "/run/x04/hold", Timeout: 10 * time.Minute, Action: "reinvite", Dir: "inactive"},
		{ID: "refused", Action: "reinvite", Dir: "sendonly", Code: 488},
		{ID: "refuse", Action: "refuse", Code: 491, Delay: 2 * time.Second},
		{ID: "pcma", Action: "reinvite", Dir: "sendrecv", Payload: 8, Video: 4002}, {ID: "end", Action: "bye"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ReadScript = %+v, %v; want %+v", got, err, want)
	}
	answer := `[{"id": "ring", "file": "/triggers/answer", "timeout": "1m", "action": "answer"}, {"id": "end", "action": "bye"}]`
	if got, err := ReadScript(strings.NewReader(answer)); err != nil || len(got) != 2 || got[0].Action != "answer" {
		t.Errorf("ReadScript(%s) = %+v, %v; want the answer step first", answer, got, err)
	}
	busy := `[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22", "code": 486}]`
	if got, err := ReadScript(strings.NewReader(busy)); err != nil || len(got) != 1 || got[0].Code != 486 {
		t.Errorf("ReadScript(%s) = %+v, %v; want an invite that gets 486", busy, got, err)
	}
	for _, when := range []string{"ringing", "early"} {
		s := `[{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22", "code": 487, "cancel": "` + when + `"}]`
		if got, err := ReadScript(strings.NewReader(s)); err != nil || len(got) != 1 || got[0].Cancel != when {
			t.Errorf("ReadScript(%s) = %+v, %v; want an invite canceled %s", s, got, err, when)
		}
	}
	reject := `[{"id": "busy", "action": "reject", "code": 486, "delay": "2s"}]`
	if got, err := ReadScript(strings.NewReader(reject)); err != nil || len(got) != 1 || got[0].Code != 486 || got[0].Delay != 2*time.Second {
		t.Errorf("ReadScript(%s) = %+v, %v; want a 486 after 2 s", reject, got, err)
	}
	for _, s := range []string{`[{"id": "a", "action": "answer", "delay": "1s"}]`, `[{"id": "ring", "action": "ring"}]`, `[{"id": "a", "action": "cross"}]`, `[{"id": "a", "action": "refuse", "code": 487}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 487, "cancel": "early", "delay": "200ms"}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 487, "cancel": "pending", "delay": "1s"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "cancel": "ringing"}]`, `[{"id": "a", "action": "invite", "to": "sip:b@x", "cancel": "answered"}]`, `[{"id": "none", "action": "silent", "delay": "45s"}]`,
		`[{"id": "a", "action": "bye", "delay": "2s"}]`,
		`[{"id": "a", "action": "answerbye", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "delay": "7s", "file": "/f", "timeout": "1m"}]`} {
		if got, err := ReadScript(strings.NewReader(s)); err != nil || len(got) != 1 {
			t.Errorf("ReadScript(%s) = %+v, %v; want one step", s, got, err)
		}
	}
	held := `[{"id": "a", "action": "invite", "to": "sip:b@x"}, {"id": "b", "action": "ack", "file": "/f", "timeout": "1s"}, {"id": "c", "action": "bye"}]`
	if got, err := ReadScript(strings.NewReader(held)); err != nil || len(got) != 3 {
		t.Errorf("ReadScript(%s) = %+v, %v; want three steps", held, got, err)
	}
	for _, bad := range []string{
		`[{"id": "a", "action": "bye"}, {"id": "a", "action": "bye"}]`,
		`[{"action": "bye"}]`,
		`[{"id": "a", "action": "bye", "file": "/f"}]`,
		`[{"id": "a", "action": "bye", "timeout": "1s"}]`,
		`[{"id": "a", "action": "bye", "file": "/f", "timeout": "soon"}]`,
		`[{"id": "a", "action": "invite"}]`,
		`[{"id": "a", "action": "bye", "to": "sip:b@x"}]`,
		`[{"id": "a", "action": "bye", "callid": "call-7"}]`,
		`[{"id": "a", "action": "bye"}, {"id": "b", "action": "invite", "to": "sip:b@x"}]`,
		`[{"id": "a", "action": "bye"}, {"id": "b", "action": "answer"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 200}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 486}, {"id": "b", "action": "bye"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 487, "cancel": "soon"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 486, "cancel": "ringing"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "cancel": "early"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 487, "cancel": "ringing", "delay": "1s"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "code": 487, "cancel": "answered"}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 488, "cancel": "pending", "delay": "1s"}]`,
		`[{"id": "a", "action": "refuse", "code": 487, "delay": "1s"}]`,
		`[{"id": "a", "action": "cross", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "bye"}, {"id": "b", "action": "cross"}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 487, "cancel": "ringing"}]`,
		`[{"id": "a", "action": "reject"}]`,
		`[{"id": "a", "action": "reject", "code": 487}]`,
		`[{"id": "a", "action": "reject", "code": 486, "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "reject", "code": 486}, {"id": "b", "action": "bye"}]`,
		`[{"id": "a", "action": "bye"}, {"id": "b", "action": "reject", "code": 486}]`,
		`[{"id": "a", "action": "ring", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "ring"}, {"id": "b", "action": "bye"}]`,
		`[{"id": "a", "action": "ring", "delay": "1s"}]`,
		`[{"id": "a", "action": "answer", "delay": "1s", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "bye", "delay": "1s", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "silent"}]`,
		`[{"id": "a", "action": "bye"}, {"id": "b", "action": "silent", "delay": "1s"}]`,
		`[{"id": "a", "action": "answerbye"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x"}, {"id": "b", "action": "ack"}]`,
		`[{"id": "a", "action": "ack", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "answer"}, {"id": "b", "action": "ack", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x", "cancel": "answered"}, {"id": "b", "action": "ack", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "invite", "to": "sip:b@x"}, {"id": "b", "action": "bye"}, {"id": "c", "action": "ack", "file": "/f", "timeout": "1s"}]`,
		`[{"id": "a", "action": "answerbye", "file": "/f", "timeout": "1s"}, {"id": "b", "action": "bye"}]`,
		`[{"id": "a", "action": "answer"}, {"id": "b", "action": "answerbye", "file": "/f", "timeout": "1s"}, {"id": "c", "action": "bye"}]`,
		`[{"id": "a", "action": "reinvite"}]`,
		`[{"id": "a", "action": "bye", "dir": "inactive"}]`,
		`[{"id": "a", "action": "cancel"}]`,
		`[{"id": "a", "action": "bye", "at": "1s"}]`,
		`[{"id": "a", "action": "bye", "code": 488}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 200}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 700}]`,
		`[{"id": "a", "action": "refuse"}]`,
		`[{"id": "a", "action": "refuse", "code": 499}]`,
		`[{"id": "a", "action": "refuse", "code": 488, "delay": "-1s"}]`,
		`[{"id": "a", "action": "refuse", "code": 488, "delay": "soon"}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendonly", "code": 488, "delay": "1s"}]`,
		`[{"id": "a", "action": "bye", "payload": 8}]`,
		`[{"id": "a", "action": "bye", "video": 4002}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendrecv", "payload": 18}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendrecv", "video": -1}]`,
		`[{"id": "a", "action": "reinvite", "dir": "sendrecv", "video": 65536}]`,
	} {
		if s, err := ReadScript(strings.NewReader(bad)); err == nil {
			t.Errorf("ReadScript(%s) = %+v, want an error", bad, s)
		}
	}
}
