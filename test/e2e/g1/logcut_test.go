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

// unread is all that kubectl logs printed, with exit status 0, for a
// container that kubelet had removed.
const unread = "unable to retrieve container logs for containerd://c2179e184ca9eee1ee0b28e40872725b9616585ab4013f7adbae244355968609"

func TestLogCut(t *testing.T) {
	const log = "time=x level=INFO msg=start\ntime=y level=INFO msg=drained\n"
	for _, tc := range []struct {
		name, log, want string
	}{
		{"whole", log, ""},
		{"empty", "", "empty"},
		{"a line cut", log + "time=z lev", "without a newline"},
		{"a record that quotes such an error", log + `time=z level=ERROR msg="failed to open log file \"0.log\""` + "\n", ""},
	} {
		if err := LogCut([]byte(tc.log)); (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: LogCut: %v, want %q", tc.name, err, tc.want)
		}
	}
	for _, text := range []string{
		unread,
		"container status is nil",
		`failed to try resolving symlinks in path "/var/log/pods/x/0.log": lstat /var/log/pods/x: no such file or directory`,
		`failed to resolve log path "/var/log/pods/x/0.log": lstat /var/log/pods/x: no such file or directory`,
		`failed to open log file "/var/log/pods/x/0.log": open /var/log/pods/x/0.log: permission denied`,
		`failed to tail -1 lines of log file "/var/log/pods/x/0.log": input/output error`,
		`failed to seek 0 in log file "/var/log/pods/x/0.log": input/output error`,
		`failed to read log file "/var/log/pods/x/0.log": read /var/log/pods/x/0.log: input/output error`,
		`failed to get parse function: unsupported log format: "\x00\x00\n"`,
	} {
		for _, l := range []string{text, log + text, log + text + "\n", log + text + log} {
			if err := LogCut([]byte(l)); err == nil || !strings.Contains(err.Error(), "did not read") {
				t.Errorf("LogCut(%q) = %v, want kubelet's error", l, err)
			}
		}
	}
}
