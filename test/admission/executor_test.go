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
	"net/http"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// withKamailio are the install arguments of witness source kamailio.
var withKamailio = []string{"--set", "witness.source=kamailio", "--set", "images.executor=executor@sha256:" + strings.Repeat("0", 64),
	"--set", "kamailio.listen=192.0.2.1:5060", "--set", "kamailio.uaList=1 192.0.2.0 24 0"}

// With witness source kamailio, the Kamailio executor writes the status of
// a ControlTerm and of a SetAuthority, and of an EndpointOwnership only a
// witness of source kamailio; an administrator writes none of them.
func TestExecutorStatusWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e, withKamailio...)
	admin, ctl, executor := kubeadmAdmin(e), ctlClient(e), e.As(executorUser, []string{"system:serviceaccounts"}, nil)

	// The chart created the instance's ControlTerm at term 0.
	path := objectPath(controlTerm(0))
	var c v1alpha1.ControlTerm
	fromObject(t, getObject(t, admin, path), &c)
	c.Status.Incarnation = "tok-1"
	untilDenied(t, admin, http.MethodPut, path+"/status", &c, "only the Kamailio executor writes the status of a ControlTerm")
	allowed(t, executor, http.MethodPut, path+"/status", &c)

	mustCreate(t, admin, setAuthority("set-1"))
	path = objectPath(setAuthority("set-1"))
	var s v1alpha1.SetAuthority
	fromObject(t, getObject(t, admin, path), &s)
	s.Status = v1alpha1.SetAuthorityStatus{Revision: 1, Incarnation: "tok-1", ReadBack: "Matched", Time: "2026-12-12T00:00:00Z"}
	untilDenied(t, admin, http.MethodPut, path+"/status", &s, "only the Kamailio executor writes the status of a SetAuthority")
	allowed(t, executor, http.MethodPut, path+"/status", &s)

	eo := endpointOwnership("worker-a")
	mustCreate(t, admin, eo)
	path = objectPath(eo)
	// status returns the record with a witness of source, and the pairs
	// of key and value besides.
	status := func(source string, kv ...any) map[string]any {
		w := map[string]any{"nonce": strings.Repeat("1", 32), "source": source, "readTime": "2026-12-09T00:00:01Z", "unattributed": 0}
		if source == "kamailio" {
			w["kamailioToken"] = "tok-1"
		}
		st := map[string]any{"witness": w}
		for i := 0; i < len(kv); i += 2 {
			st[kv[i].(string)] = kv[i+1]
		}
		obj := getObject(t, admin, path)
		obj["status"] = st
		return obj
	}
	untilDenied(t, executor, http.MethodPut, path+"/status", status("none"), "the Kamailio executor writes only witnesses of source kamailio")
	denied(t, ctl, http.MethodPut, path+"/status", status("kamailio"), "voip-controller writes only witnesses of source none")
	request := map[string]any{"nonce": strings.Repeat("2", 32), "setIDs": []any{1}}
	denied(t, executor, http.MethodPut, path+"/status", status("kamailio", "witnessRequest", request),
		"the Kamailio executor writes only status.witness")
	allowed(t, executor, http.MethodPut, path+"/status", status("kamailio"))
}
