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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const turn = `{"session":"a","epoch":1,"turn":1,"request":"r","text":"hello"}` + "\n"

func request(t *testing.T, h http.Handler, method, path, body string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d", method, path, w.Code, status)
	}
	return w.Body.String()
}

func TestProbe(t *testing.T) {
	if got := probe(); got != 193585914 {
		t.Errorf("probe() = %d, want 193585914", got)
	}
}

func TestTurn(t *testing.T) {
	h := handler(false, new(atomic.Bool))
	request(t, h, "GET", "/readyz", "", http.StatusOK)
	if got := request(t, h, "POST", "/turn", turn, http.StatusOK); got != turn {
		t.Errorf("turn = %s, want %s", got, turn)
	}
	request(t, h, "POST", "/turn", "{}", http.StatusBadRequest)
	request(t, h, "GET", "/eviction", "", http.StatusNotFound)
}

func TestInstance(t *testing.T) {
	type answer struct {
		Instance string
		Requests int
	}
	get := func(h http.Handler) (a answer) {
		t.Helper()
		if err := json.Unmarshal([]byte(request(t, h, "GET", "/instance", "", http.StatusOK)), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	h := handler(false, new(atomic.Bool))
	a, b, other := get(h), get(h), get(handler(false, new(atomic.Bool)))
	if len(a.Instance) != 32 || a.Requests != 1 || b != (answer{a.Instance, 2}) {
		t.Errorf("instance = %+v then %+v, want one name and counts 1 and 2", a, b)
	}
	if other.Instance == a.Instance {
		t.Errorf("two workers have the name %s", a.Instance)
	}
}

func TestEviction(t *testing.T) {
	var evicted atomic.Bool
	h := handler(true, &evicted)
	request(t, h, "POST", "/turn", turn, http.StatusOK)
	evicted.Store(true)
	request(t, h, "POST", "/turn", turn, http.StatusServiceUnavailable)
	request(t, h, "POST", "/eviction", "x", http.StatusBadRequest)
	if got, want := request(t, h, "GET", "/eviction", "", http.StatusOK), `{"evicted":true}`+"\n"; got != want {
		t.Errorf("eviction = %s, want %s", got, want)
	}
	request(t, h, "POST", "/eviction", "", http.StatusOK)
	request(t, h, "POST", "/turn", turn, http.StatusOK)
}

func TestStream(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
		many, ok       bool
	}{
		{"one", turn + turn, turn, false, true},
		{"many", turn + turn, turn + turn, true, true},
		{"none", "", "", true, false},
		{"bad second", turn + "{}\n", turn, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := stream(strings.NewReader(tc.in), &out, tc.many)
			if (err == nil) != tc.ok || out.String() != tc.want {
				t.Errorf("stream() = %v and %q, want ok %v and %q", err, out.String(), tc.ok, tc.want)
			}
		})
	}
}
