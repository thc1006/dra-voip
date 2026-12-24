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

package admission

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// auditPolicy logs each request when it completes, without its body.
const auditPolicy = `apiVersion: audit.k8s.io/v1
kind: Policy
omitStages: [RequestReceived]
rules:
  - level: Metadata
`

// auditEnd starts the path of each request that audited waits for.
const auditEnd = "/audit-end"

// request is one request of an audit log, as "group/resource verb" with
// core for "", and its status code.
type request struct {
	perm string
	code int
}

// startAuditedEnv starts an env whose kube-apiserver writes an audit log
// at the returned path.
func startAuditedEnv(t *testing.T) (*env, string) {
	t.Helper()
	dir := t.TempDir()
	policy, log := filepath.Join(dir, "policy.yaml"), filepath.Join(dir, "audit.log")
	if err := os.WriteFile(policy, []byte(auditPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	return startEnv(t, "--audit-policy-file="+policy, "--audit-log-path="+log), log
}

// audited returns the resource requests that user sent, from the audit log
// at path. It sends one more request as user and waits until the log has
// it, so that the requests user sent before are in the log too.
func audited(t *testing.T, e *env, path, user string) []request {
	t.Helper()
	mark := fmt.Sprintf("%s/%d", auditEnd, time.Now().UnixNano())
	e.As(user, nil, nil).Do(t, http.MethodGet, mark, nil)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		reqs, end, err := readAudit(path, user, mark)
		if err != nil {
			t.Fatal(err)
		}
		if end {
			return reqs
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit log %s has no request of %s for %s after 10 s", path, mark, user)
		}
	}
}

// readAudit returns the resource requests of user in the audit log at
// path, and whether the log has user's request of mark. A last line
// without its newline is still being written; it is left for the next read.
func readAudit(path, user, mark string) ([]request, bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	var reqs []request
	end := false
	s := bufio.NewScanner(bytes.NewReader(b[:bytes.LastIndexByte(b, '\n')+1]))
	for s.Scan() {
		var ev struct {
			Verb, RequestURI       string
			User, ImpersonatedUser struct{ Username string }
			ObjectRef              *struct{ Resource, Subresource, APIGroup string }
			ResponseStatus         struct{ Code int }
		}
		if err := json.Unmarshal(s.Bytes(), &ev); err != nil {
			return nil, false, fmt.Errorf("audit log %s: %w", path, err)
		}
		if cmp.Or(ev.ImpersonatedUser.Username, ev.User.Username) != user {
			continue
		}
		end = end || ev.RequestURI == mark
		if r := ev.ObjectRef; r != nil {
			res := cmp.Or(r.APIGroup, "core") + "/" + r.Resource
			if r.Subresource != "" {
				res += "/" + r.Subresource
			}
			reqs = append(reqs, request{res + " " + ev.Verb, ev.ResponseStatus.Code})
		}
	}
	if err := s.Err(); err != nil {
		return nil, false, fmt.Errorf("audit log %s: %w", path, err)
	}
	return reqs, end, nil
}

// readAudit reads a log that kube-apiserver is writing, and fails on a
// line it cannot read whole.
func TestReadAudit(t *testing.T) {
	pods := `{"verb":"list","user":{"username":"oncall"},"objectRef":{"resource":"pods"},"responseStatus":{"code":200}}` + "\n"
	end := `{"verb":"get","requestURI":"` + auditEnd + `","user":{"username":"oncall"},"responseStatus":{"code":404}}` + "\n"
	for _, c := range []struct {
		name, log string
		want      []request
		end       bool
		err       error
	}{
		{"whole lines", pods + end, []request{{"core/pods list", 200}}, true, nil},
		{"last line half written", pods + end[:20], []request{{"core/pods list", 200}}, false, nil},
		{"line too long", pods + strings.Repeat(" ", bufio.MaxScanTokenSize) + "\n", nil, false, bufio.ErrTooLong},
		{"lines after the end", end + pods, []request{{"core/pods list", 200}}, true, nil},
	} {
		path := filepath.Join(t.TempDir(), "audit.log")
		if err := os.WriteFile(path, []byte(c.log), 0o600); err != nil {
			t.Fatal(err)
		}
		got, end, err := readAudit(path, "oncall", auditEnd)
		if !slices.Equal(got, c.want) || end != c.end || !errors.Is(err, c.err) {
			t.Errorf("%s: %v, end %t, %v; want %v, end %t, %v", c.name, got, end, err, c.want, c.end, c.err)
		}
	}
}

// The audit log names who sent each request, what it asked for and what
// it got, also for an impersonated user.
func TestAuditedEnv(t *testing.T) {
	e, log := startAuditedEnv(t)
	e.As("oncall", nil, nil).Do(t, http.MethodGet, collection("dra.voip/v1alpha1", "SetAuthority", ""), nil)
	e.Admin().Do(t, http.MethodGet, collection("v1", "Node", ""), nil)
	got := audited(t, e, log, "oncall")
	if want := []request{{"dra.voip/setauthorities list", http.StatusForbidden}}; !slices.Equal(got, want) {
		t.Errorf("audited oncall: %v, want %v", got, want)
	}
}
