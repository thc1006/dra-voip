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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// fileVM keeps files written through sh -c 'cat > "$1"', sha256sum and mv.
// cut shortens each write by that many bytes.
func fileVM(t *testing.T, cut int) (*fakeVMs, map[string][]byte) {
	files := map[string][]byte{}
	f := &fakeVMs{t: t}
	f.answer = func(c vmCall) (string, string, error) {
		a := c.argv
		switch {
		case len(a) == 7 && a[2] == "sh" && a[4] == `umask 077 && cat > "$1"`:
			files[a[6]] = c.stdin[:len(c.stdin)-cut]
		case len(a) == 5 && a[2] == "sha256sum":
			b, ok := files[a[4]]
			if !ok {
				return "", "no such file", &lab.ExitError{Code: 1}
			}
			sum := sha256.Sum256(b)
			return hex.EncodeToString(sum[:]) + "  " + a[4] + "\n", "", nil
		case len(a) == 7 && a[2] == "mv":
			files[a[6]] = files[a[5]]
			delete(files, a[5])
		default:
			t.Errorf("unexpected command %q", a)
		}
		return "", "", nil
	}
	return f, files
}

func TestKamailioManifestInstall(t *testing.T) {
	f, files := fileVM(t, 0)
	if err := InstallKamailio(t.Context(), f.exec, testSSH(t), cpAddr, testRunID); err != nil {
		t.Fatal(err)
	}
	want, _ := KamailioStaticPod(testRunID)
	if string(files[KamailioManifest]) != string(want) || len(files) != 1 {
		t.Errorf("files on cp %v, want only %s", files, KamailioManifest)
	}
	calls := f.argvs()
	if len(calls) != 3 || !strings.Contains(calls[0], "cat > ") || !strings.Contains(calls[1], "sha256sum") || !strings.Contains(calls[2], " mv ") {
		t.Fatalf("commands on cp %q, want write, sha256sum, mv", calls)
	}
	staging := f.calls[0].argv[6]
	if path.Dir(staging) != "/etc/kubernetes" || path.Base(staging)[0] == '.' {
		t.Errorf("staging file %s, want one beside the manifest directory", staging)
	}
	for _, c := range f.calls {
		if c.host != cpAddr.String() || !slices.Equal(c.argv[:2], []string{"sudo", "-n"}) {
			t.Errorf("command %q on %s, want sudo -n on cp", c.argv, c.host)
		}
	}
}

func TestKamailioManifestInstallTruncated(t *testing.T) {
	f, files := fileVM(t, 10)
	if err := InstallKamailio(t.Context(), f.exec, testSSH(t), cpAddr, testRunID); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("InstallKamailio = %v, want a sha256 mismatch", err)
	}
	if _, ok := files[KamailioManifest]; ok || slices.ContainsFunc(f.argvs(), func(s string) bool { return strings.Contains(s, " mv ") }) {
		t.Errorf("a truncated manifest was moved into place: %q", f.argvs())
	}
}

// mirrorJSON is kamailio-cp as kubectl prints it: uid is the API server's,
// config.mirror the static Pod's.
func mirrorJSON(apiUID, static, run, containerID string) string {
	return fmt.Sprintf(`{"metadata":{"name":"kamailio-cp","uid":%q,"annotations":{"kubernetes.io/config.mirror":%q,%q:%q}},
		"status":{"containerStatuses":[{"name":"kamailio","containerID":%q}]}}`, apiUID, static, RunKey, run, containerID)
}

func TestWaitKamailioNewUID(t *testing.T) {
	const prev = "aaaa"
	pods := []string{
		"", // not found yet
		mirrorJSON("api-1", prev, "20261207T080000Z-0000", "containerd://old"),
		mirrorJSON("api-3", "cccc", "20261207T085959Z-1111", "containerd://other"),
		mirrorJSON("api-2", "bbbb", testRunID, ""),
		mirrorJSON("api-2", "bbbb", testRunID, "containerd://new"),
	}
	logs := map[string][]string{"old": {"G0-READY"}, "other": {"G0-READY"}, "new": {"starting", "starting\nG0-READY"}}
	f := &fakeVMs{t: t}
	f.answer = func(c vmCall) (string, string, error) {
		switch {
		case slices.Contains(c.argv, "kubectl"):
			p := pods[0]
			if len(pods) > 1 {
				pods = pods[1:]
			}
			if p == "" {
				return "", `Error from server (NotFound): pods "kamailio-cp" not found`, &lab.ExitError{Code: 1}
			}
			return p, "", nil
		case slices.Equal(c.argv[:4], []string{"sudo", "-n", "crictl", "logs"}):
			id := c.argv[4]
			l := logs[id]
			if len(l) > 1 {
				logs[id] = l[1:]
			}
			return "", l[0], nil
		}
		t.Errorf("unexpected command %q", c.argv)
		return "", "", nil
	}
	saved := pollEvery
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = saved })
	uid, err := WaitKamailio(t.Context(), f.exec, testSSH(t), cpAddr, testRunID, prev, 5*time.Second)
	if err != nil || uid != "bbbb" {
		t.Fatalf("WaitKamailio = %q, %v; want the static Pod's UID bbbb", uid, err)
	}
	for _, c := range f.argvs() {
		if strings.Contains(c, "crictl logs old") || strings.Contains(c, "crictl logs other") {
			t.Errorf("read the log of the earlier run's container: %s", c)
		}
	}
}

func TestWaitKamailioSameUID(t *testing.T) {
	f := &fakeVMs{t: t, answer: func(c vmCall) (string, string, error) {
		if slices.Contains(c.argv, "kubectl") {
			return mirrorJSON("api-2", "aaaa", testRunID, "containerd://x"), "", nil
		}
		return "", "G0-READY", nil
	}}
	saved := pollEvery
	pollEvery = time.Millisecond
	t.Cleanup(func() { pollEvery = saved })
	_, err := WaitKamailio(t.Context(), f.exec, testSSH(t), cpAddr, testRunID, "aaaa", 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "aaaa") {
		t.Errorf("WaitKamailio on the earlier static Pod = %v, want an error naming its UID", err)
	}
}
