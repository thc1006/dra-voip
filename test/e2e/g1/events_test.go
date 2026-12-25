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

package g1

import (
	"strings"
	"testing"
)

func TestReadEvents(t *testing.T) {
	log := `time=x level=INFO msg="self check"
dravoip-event {"seq":1,"bootID":"b","boottime":5,"realtime":6,"kind":"register","data":{"node":"w"}}
dravoip-event {"seq":2,"bootID":"b","boottime":7,"realtime":8,"kind":"block-state","data":{"block":"b0"}}
`
	got, err := ReadEvents(strings.NewReader(log))
	if err != nil || len(got) != 2 || got[0].Kind != "register" || got[1].Seq != 2 || string(got[1].Data) != `{"block":"b0"}` {
		t.Fatalf("ReadEvents: got %+v, %v", got, err)
	}
	if got, err := ReadEvents(strings.NewReader(log + "dravoip-event {\"seq\":\n")); err == nil || len(got) != 2 {
		t.Errorf("ReadEvents of a cut event line: %d events, %v, want the 2 before it and an error", len(got), err)
	}
	// The observer's record after a hard reset of worker-a, as the lab
	// left it on 2026-12-10.
	reset := "dravoip-event {\"seq\":9,\"bootID\":\"old\",\"kind\":\"inotify\",\"data\":{}}\n" + strings.Repeat("\x00", 1325) +
		"dravoip-event {\"seq\":1,\"bootID\":\"new\",\"kind\":\"start\",\"data\":{}}\n"
	if got, err := ReadEvents(strings.NewReader(reset)); err != nil || len(got) != 2 || got[1].BootID != "new" || got[1].Seq != 1 {
		t.Errorf("ReadEvents after zeros: got %+v, %v", got, err)
	}
}
