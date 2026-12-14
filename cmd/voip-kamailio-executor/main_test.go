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
		args []string
		want string
	}{
		{nil, "--control-term, --ctl and --database are required"},
		{[]string{"--control-term=kamailio-0", "--ctl=/run/kamailio/kamailio_ctl"}, "are required"},
		{[]string{"--control-term=kamailio-0", "--ctl=c", "--database=d", "extra"}, `unexpected argument "extra"`},
		{[]string{"--bogus"}, "-bogus"},
	} {
		var stderr bytes.Buffer
		if rc := run(tc.args, &stderr); rc != 2 || !strings.Contains(stderr.String(), tc.want) {
			t.Errorf("%q: exit %d, stderr %q", tc.args, rc, stderr.String())
		}
	}
}
