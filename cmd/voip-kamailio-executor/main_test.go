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

package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestMainUsage(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "no flags", want: "--control-term, --ctl and --database are required"},
		{name: "no database", args: []string{"--control-term=kamailio-0", "--ctl=/run/kamailio/kamailio_ctl"}, want: "are required"},
		{name: "an argument", args: []string{"--control-term=kamailio-0", "--ctl=c", "--database=d", "extra"}, want: `unexpected argument "extra"`},
		{name: "unknown flag", args: []string{"--bogus"}, want: "-bogus"},
		{name: "metrics on every address", args: []string{"--control-term=kamailio-0", "--ctl=c", "--database=d", "--metrics-address=0.0.0.0:9100"},
			want: `--metrics-address "0.0.0.0:9100": not one address and port`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if rc := run(t.Context(), tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Errorf("run(%q) = %d, stderr %q; want 2 and %q", tc.args, rc, stderr.String(), tc.want)
			}
		})
	}
}
