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

package controller

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// /readyz fails while any readiness check fails. /livez passes while no
// leader election is checked.
func TestHealth(t *testing.T) {
	h := NewHealth()
	var a, b atomic.Bool
	h.Ready(a.Load)
	h.Ready(b.Load)
	for _, c := range []struct {
		a, b bool
		want int
	}{{false, false, 503}, {true, false, 503}, {false, true, 503}, {true, true, 200}} {
		a.Store(c.a)
		b.Store(c.b)
		if got := probe(h, "/readyz"); got != c.want {
			t.Errorf("checks %t and %t: /readyz %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if got := probe(h, "/livez"); got != http.StatusOK {
		t.Errorf("/livez %d, want 200", got)
	}
}

// probe returns the status of a GET of path from h.
func probe(h *Health, path string) int {
	w := httptest.NewRecorder()
	h.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code
}
