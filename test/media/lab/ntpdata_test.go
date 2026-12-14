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

package lab

import (
	"strings"
	"testing"
)

const ntpdataText = `Remote address  : 10.78.0.1 (0A4E0001)
Remote port     : 123
Local address   : 10.78.0.21 (0A4E0015)
Leap status     : Normal
Version         : 4
Mode            : Server
Stratum         : 10
Poll interval   : 6 (64 seconds)
Precision       : -25 (0.000000030 seconds)
Root delay      : 0.000000 seconds
Root dispersion : 0.000000 seconds
Reference ID    : 7F7F0101 ()
`

func TestParseNTPData(t *testing.T) {
	got, err := ParseNTPData(ntpdataText)
	if err != nil {
		t.Fatal(err)
	}
	if want := (NTPData{Stratum: 10, RefID: "7F7F0101"}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
	got, err = ParseNTPData("Stratum: 3\nRoot delay :  0.000250 seconds\nRoot dispersion\t: 0.5 seconds\nReference ID:C0000201 (ntp)\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := (NTPData{Stratum: 3, RootDelay: 0.00025, RootDispersion: 0.5, RefID: "C0000201"}); got != want {
		t.Errorf("odd spacing: got %+v, want %+v", got, want)
	}
}

func TestParseNTPDataRejects(t *testing.T) {
	without := func(key string) string {
		var b strings.Builder
		for l := range strings.Lines(ntpdataText) {
			if !strings.HasPrefix(l, key) {
				b.WriteString(l)
			}
		}
		return b.String()
	}
	for name, text := range map[string]string{
		"no stratum":         without("Stratum"),
		"no root delay":      without("Root delay"),
		"no root dispersion": without("Root dispersion"),
		"no reference ID":    without("Reference ID"),
		"twice":              ntpdataText + "Stratum         : 2\n",
		"NaN":                strings.Replace(ntpdataText, "0.000000 seconds", "NaN seconds", 1),
		"Inf":                strings.Replace(ntpdataText, "0.000000 seconds", "+Inf seconds", 1),
		"milliseconds":       strings.Replace(ntpdataText, "0.000000 seconds", "0.000000 ms", 1),
		"no unit":            strings.Replace(ntpdataText, "0.000000 seconds", "0.000000", 1),
		"stratum text":       strings.Replace(ntpdataText, "Stratum         : 10", "Stratum         : ten", 1),
		"empty":              "",
		"chronyc error":      "506 Cannot talk to daemon\n",
	} {
		if got, err := ParseNTPData(text); err == nil {
			t.Errorf("%s: got %+v, want an error", name, got)
		}
	}
}

func TestSelectedSource(t *testing.T) {
	for _, c := range []struct {
		name, csv, want string
		ok              bool
	}{
		{"selected", "^,-,192.0.2.1,2,6,377,12,0.000012,0.000012,0.000300\n^,*,192.0.2.2,2,6,377,13,0.000010,0.000010,0.000200\n", "192.0.2.2", true},
		{"none selected", "^,+,192.0.2.1,2,6,377,12,0.000012,0.000012,0.000300\n", "", false},
		{"selected peer", "=,*,192.0.2.3,2,6,377,12,0.0,0.0,0.0\n", "", false},
		{"empty", "", "", false},
		{"no name", "^,*,,2,6,377,12,0.0,0.0,0.0\n", "", false},
		{"two selected", "^,*,192.0.2.1,2,6,377,12,0,0,0\n^,*,192.0.2.2,2,6,377,12,0,0,0\n", "", false},
		{"selected reference clock", "#,*,PHC0,0,2,377,2,0.000000001,0.000000001,0.000000114\n^,?,192.0.2.1,2,6,377,17,0.000652,0.000652,0.004\n", "PHC0", true},
		{"clock a falseticker", "#,x,PHC0,0,2,377,5,0.002836,0.002836,0.000000114\n^,*,192.0.2.2,2,6,377,22,-0.0015,-0.0043,0.0036\n", "192.0.2.2", true},
		{"clock and server selected", "#,*,PHC0,0,2,377,2,0,0,0\n^,*,192.0.2.2,2,6,377,12,0,0,0\n", "", false},
	} {
		if got, ok := SelectedSource(c.csv); got != c.want || ok != c.ok {
			t.Errorf("%s: got %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
