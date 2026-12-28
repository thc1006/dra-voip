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

package g3

import (
	"errors"
	"testing"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// judgeAs makes run and err the judgment of the call in dir until the test
// ends.
func judgeAs(t *testing.T, dir string, run runjson.Run, err error) {
	old := judgeCheck
	t.Cleanup(func() { judgeCheck = old })
	judgeCheck = func(d string) (runjson.Run, error) {
		if d != dir {
			t.Errorf("judged the call in %s, want %s", d, dir)
		}
		return run, err
	}
}

func m01Call(verdict string, reasons ...runjson.Reason) runjson.Run {
	return runjson.Run{CaseID: "M01", Files: []runjson.File{{ID: "tap-lm-worker-c-pcap"}}, Verdict: &runjson.Verdict{Value: runjson.VerdictValue(verdict), Reasons: reasons}}
}

// callThroughC judges the call alone; TestD13CallTransfer has it beside the
// transfer.
func TestD13CallCall(t *testing.T) {
	noTap, m02, notStarted := m01Call("PASS"), m01Call("PASS"), m01Call("PASS")
	noTap.Files, m02.CaseID, notStarted.NotStarted = nil, "M02", []runjson.Reason{"precondition/clock"}
	for _, tc := range []struct {
		name, stopped string
		run           runjson.Run
		err           error
		want          runjson.JudgmentResult
	}{
		{name: "passes", run: m01Call("PASS"), want: "holds"},
		{name: "fails the oracle", run: m01Call("FAIL", "content/tone: silence"), want: "fail"},
		{name: "void", run: m01Call("INVALID"), want: "void"},
		{name: "not judged", err: errors.New("no capture"), want: "void"},
		{name: "not started", run: notStarted, want: "void"},
		{name: "without worker-c's tap", run: noTap, want: "void"},
		{name: "of another case", run: m02, want: "void"},
		{name: "relay-2 no candidate", stopped: "relay", want: "fail"},
		{name: "stopped at retire", stopped: "retire", want: "void"},
	} {
		judgeAs(t, "call", tc.run, tc.err)
		if o := callThroughC("call", tc.stopped); o.Kind != "d13-call" || o.Result != tc.want {
			t.Errorf("%s: %+v, want %s", tc.name, o, tc.want)
		}
	}
}
