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

package g0b

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLabOpsTeardown(t *testing.T) {
	for _, left := range []string{"", "pod/relay-1\n"} {
		f := newLabFake(t)
		f.answer = func(_ string, argv []string) (string, error, bool) {
			switch cmd := strings.Join(argv, " "); {
			case strings.Contains(cmd, "logs -n kube-system kamailio-cp"):
				return "kamailio log\n", nil, true
			case strings.Contains(cmd, "get pods -n dravoip-g0b"):
				return left, nil, true
			case strings.Contains(cmd, "delete pods"), strings.HasPrefix(cmd, "sudo -n rm -f"), argv[0] == "sh" && strings.Contains(cmd, "podman"):
				return "", nil, true
			}
			return "", nil, false
		}
		d := testDeps(t, f)
		rc := RunContext{RunID: "20261207T120000Z-a1b2", Dir: t.TempDir()}
		if err := os.MkdirAll(filepath.Join(rc.Dir, "logs"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := labOps{d}.teardown(context.Background(), rc)
		if (err != nil) != (left != "") {
			t.Errorf("left %q: %v", left, err)
		}
		if b, _ := os.ReadFile(filepath.Join(rc.Dir, "logs/dravoip-g0b-kamailio.log")); string(b) != "kamailio log\n" {
			t.Errorf("Kamailio log %q", b)
		}
		if n := len(f.called("rm -f dravoip-g0b-ua-")); n != 4 {
			t.Errorf("%d UA containers removed, want 4: %q", n, f.calls)
		}
	}
}
