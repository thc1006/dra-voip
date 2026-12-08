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
	"testing"
)

func TestLedgerVAP(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	const msg = "voip-relays-ledger keeps every relay name"
	ctl := e.As(ctlUser, []string{"system:serviceaccounts"}, nil)
	cm := func(ns, name string, labels, data map[string]any) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": name, "namespace": ns, "labels": labels}, "data": data}
	}
	ledger := func(data map[string]any) map[string]any { return cm(managed, "voip-relays-ledger", nil, data) }
	path := objectPath(ledger(nil))
	full := map[string]any{"relay-1": "", "relay-2": "0b7d5c4e-8a49-4c51-9f0d-3e2a1b6c7d8e",
		"ledger_initialized": "u1", "ledger_replaced_token": "t1"}
	without := func(k string) map[string]any {
		m := map[string]any{}
		for key, v := range full {
			if key != k {
				m[key] = v
			}
		}
		return m
	}
	with := func(k, v string) map[string]any {
		m := without(k)
		m[k] = v
		return m
	}

	// Deleting and creating the ledger are not covered.
	reset := func() {
		t.Helper()
		allowed(t, e.Admin(), http.MethodDelete, path, nil)
		mustCreate(t, e.Admin(), ledger(full))
	}
	reset()
	untilDenied(t, ctl, http.MethodPut, path, ledger(without("relay-1")), msg)
	for _, c := range []struct {
		who  *client
		data map[string]any
	}{
		{ctl, without("relay-2")},
		{ctl, with("relay-2", "5f3c2a1b-0d9e-4f8a-b7c6-1e2d3c4b5a69")},
		{e.Admin(), without("relay-2")},
		{ctl, nil},
	} {
		denied(t, c.who, http.MethodPut, path, ledger(c.data), msg)
	}
	for _, obj := range []map[string]any{
		ledger(with("relay-3", "")),
		ledger(with("relay-1", "9a8b7c6d-5e4f-4a3b-8c2d-1e0f9a8b7c6d")),
		ledger(with("ledger_initialized", "u2")),
		ledger(without("ledger_replaced_token")),
		cm(managed, "voip-relays-ledger", map[string]any{"a": "b"}, full),
	} {
		reset()
		allowed(t, ctl, http.MethodPut, path, obj)
	}

	// Another ConfigMap, and a ledger outside the managed namespaces.
	for _, ns := range []string{managed, unmanaged} {
		name := map[string]string{managed: "other", unmanaged: "voip-relays-ledger"}[ns]
		mustCreate(t, e.Admin(), cm(ns, name, nil, full))
		allowed(t, e.Admin(), http.MethodPut, objectPath(cm(ns, name, nil, nil)), cm(ns, name, nil, nil))
	}
}
