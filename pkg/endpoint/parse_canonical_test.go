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

package endpoint

import (
	"errors"
	"strings"
	"testing"
)

func TestParseCanonical(t *testing.T) {
	want := labA1()
	def := string(CanonicalBytes(want))
	got, err := ParseCanonical([]byte(def))
	if err != nil || got != want {
		t.Fatalf("ParseCanonical(%q) = %+v, %v; want %+v", def, got, err, want)
	}
	for _, c := range []struct{ name, def string }{
		{"schema line", strings.Replace(def, SchemaLine, "dra-voip-block-v1", 1)},
		{"no final newline", strings.TrimSuffix(def, "\n")},
		{"extra line", def + "x=1\n"},
		{"missing line", strings.Replace(def, "kamailioSetID=1\n", "", 1)},
		{"lines swapped", strings.Replace(def, "realm=lab\nlocalIP=10.77.0.11", "localIP=10.77.0.11\nrealm=lab", 1)},
		{"CRLF", strings.ReplaceAll(def, "\n", "\r\n")},
		{"zero-padded number", strings.Replace(def, "kamailioSetID=1", "kamailioSetID=01", 1)},
		{"plus sign", strings.Replace(def, "media=udp:20000", "media=udp:+20000", 1)},
		{"upper-case transport", strings.Replace(def, "gateIngress=udp:", "gateIngress=UDP:", 1)},
		{"IP spelling", strings.Replace(def, "advertisedIP=10.77.0.11", "advertisedIP=10.77.0.011", 1)},
		{"no port", strings.Replace(def, ":26001\n", "\n", 1)},
		{"media not udp", strings.Replace(def, "media=udp:", "media=tcp:", 1)},
	} {
		if c.def == def {
			t.Fatalf("%s: the input did not change", c.name)
		}
		if _, err := ParseCanonical([]byte(c.def)); err == nil {
			t.Errorf("%s: %q parsed", c.name, c.def)
		}
	}
	// A field ParseBlock refuses keeps its *FieldError.
	odd := strings.Replace(def, "media=udp:20000", "media=udp:20001", 1)
	if _, err := ParseCanonical([]byte(odd)); !errors.As(err, new(*FieldError)) {
		t.Errorf("odd first port: %v, want a *FieldError", err)
	}
}
