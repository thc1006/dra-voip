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

package clock_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/clock"
)

const host = "host 6b2f0c1e-3c55-4c1e-9a43-57c0de6a1f00 812 4410\n"

var vm = clock.Identity{BootID: "1d3e5c7a-9b2f-4e61-8c0d-2a4b6c8e0f12", PID: 97, Start: 1530}

func TestParseProbes(t *testing.T) {
	const probes = "0 1000 1300 1400 1700 0 2 1d3e5c7a-9b2f-4e61-8c0d-2a4b6c8e0f12 97 1530\n" +
		"lost 1 3000 0\n" +
		"3 7000 7250 7300 7600 0 2 1d3e5c7a-9b2f-4e61-8c0d-2a4b6c8e0f12 97 1530\n"
	wantHost := clock.Identity{BootID: "6b2f0c1e-3c55-4c1e-9a43-57c0de6a1f00", PID: 812, Start: 4410}
	wantProbes := []clock.Probe{
		{Seq: 0, T1: 1000, T2: 1300, T3: 1400, T4: 1700, StepsVM: 2, VM: vm},
		{Seq: 1, T1: 3000, Lost: true},
		{Seq: 3, T1: 7000, T2: 7250, T3: 7300, T4: 7600, StepsVM: 2, VM: vm},
	}
	for _, tc := range []struct {
		name, final string
		want        *clock.Final
	}{
		{"final", "final 0 2 1d3e5c7a-9b2f-4e61-8c0d-2a4b6c8e0f12 97 1530\n",
			&clock.Final{StepsVM: 2, VM: vm}},
		{"final-missing", "final-missing 1\n", &clock.Final{StepsHost: 1, Missing: true}},
		{"no final", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, err := clock.ParseProbes(strings.NewReader(host + probes + tc.final))
			if err != nil {
				t.Fatal(err)
			}
			want := clock.Record{Host: wantHost, Probes: wantProbes, Final: tc.want, Gaps: 1}
			if !reflect.DeepEqual(rec, want) {
				t.Errorf("got %+v, want %+v", rec, want)
			}
		})
	}
}

func TestParseProbesErrors(t *testing.T) {
	const p0 = "0 1000 1300 1400 1700 0 2 b 97 1530\n"
	for name, in := range map[string]string{
		"empty":                "",
		"no host line":         p0,
		"host fields":          "host b 812\n" + p0,
		"second host line":     host + p0 + host,
		"probe fields":         host + "0 1000 1300 1400 1700 0 2 b 97\n",
		"lost fields":          host + "lost 0 1000\n",
		"final fields":         host + p0 + "final 0 2 b 97\n",
		"final-missing fields": host + p0 + "final-missing 0 2\n",
		"not a number":         host + "0 1000 x 1400 1700 0 2 b 97 1530\n",
		"empty boot ID":        host + "0 1000 1300 1400 1700 0 2  97 1530\n",
		"sequence goes back":   host + p0 + "lost 2 3000 0\nlost 1 5000 0\n",
		"sequence repeats":     host + p0 + "lost 0 3000 0\n",
		"sequence wraps":       host + "lost 9223372036854775807 1000 0\nlost 0 3000 0\n",
		"line after final":     host + p0 + "final-missing 0\nlost 1 3000 0\n",
		"no newline":           host + strings.TrimSuffix(p0, "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			if rec, err := clock.ParseProbes(strings.NewReader(in)); err == nil {
				t.Errorf("got %+v and no error", rec)
			}
		})
	}
}
