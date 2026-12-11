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
	"encoding/json"
	"net/http"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// getAs reads the object at path into out as c.
func getAs(t *testing.T, c *client, path string, out any) {
	t.Helper()
	code, body := c.Do(t, http.MethodGet, path, nil)
	if err := json.Unmarshal(body, out); code != http.StatusOK || err != nil {
		t.Fatalf("GET %s: %d %s", path, code, body)
	}
}

func controlTerm(term int64) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "ControlTerm",
		"metadata": map[string]any{"name": "kamailio-0"}, "spec": map[string]any{"term": term}}
}

// A ControlTerm keeps its term and fence ACK through kube-apiserver, and
// its term never goes down.
func TestControlTermRoundTrip(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	path := objectPath(controlTerm(0))
	mustCreate(t, e.Admin(), controlTerm(0))
	var c v1alpha1.ControlTerm
	getAs(t, e.Admin(), path, &c)
	if c.Spec.Term != 0 || c.Status != (v1alpha1.ControlTermStatus{}) {
		t.Errorf("read back spec %+v status %+v, want term 0 and no status", c.Spec, c.Status)
	}
	c.Spec.Term = 1
	allowed(t, e.Admin(), http.MethodPut, path, &c)
	getAs(t, e.Admin(), path, &c)
	c.Status.FenceAck = v1alpha1.FenceAck{Term: 1, Incarnation: "tok-1", Time: "2026-12-12T00:00:00Z"}
	allowed(t, e.Admin(), http.MethodPut, path+"/status", &c)
	var got v1alpha1.ControlTerm
	getAs(t, e.Admin(), path, &got)
	if got.Spec != c.Spec || got.Status != c.Status {
		t.Errorf("read back %+v %+v, want %+v %+v", got.Spec, got.Status, c.Spec, c.Status)
	}
	got.Spec.Term = 0
	denied(t, e.Admin(), http.MethodPut, path, &got, "spec.term never goes down")
}
