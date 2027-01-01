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

package wire

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var hello = Turn{Session: "s", Epoch: 1, Turn: 2, Request: "r", Text: "hello"}

func TestDecode(t *testing.T) {
	const good = `{"session":"s","epoch":1,"turn":2,"request":"r","text":"hello"}`
	for _, tc := range []struct {
		name, in string
		ok       bool
	}{
		{"good", good, true},
		{"trailing newline", good + "\n", true},
		{"empty", "", false},
		{"array", "[]", false},
		{"no fields", "{}", false},
		{"two turns", good + good, false},
		{"cut", good[:len(good)-1], false},
		{"too long", good + strings.Repeat(" ", Limit), false},
		{"repeated field", strings.Replace(good, "{", `{"text":"a",`, 1), false},
		{"other spelling", strings.Replace(good, "text", "Text", 1), false},
		{"unknown field", strings.Replace(good, "{", `{"route":"a",`, 1), false},
		{"zero epoch", strings.Replace(good, `"epoch":1`, `"epoch":0`, 1), false},
		{"control character", strings.Replace(good, "hello", `a\u0000b`, 1), false},
		{"long text", strings.Replace(good, "hello", strings.Repeat("a", 513), 1), false},
		{"not UTF-8", strings.Replace(good, "hello", "\xff", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Decode(strings.NewReader(tc.in))
			if (err == nil) != tc.ok {
				t.Fatalf("Decode(%.80q) = %v, want ok %v", tc.in, err, tc.ok)
			}
			if tc.ok && got != hello {
				t.Errorf("Decode(%q) = %+v, want %+v", tc.in, got, hello)
			}
		})
	}
}

// FuzzDecode checks that a Turn Decode takes can be sent on.
func FuzzDecode(f *testing.F) {
	longest := Turn{Session: strings.Repeat("<", 128), Epoch: 1 << 63, Turn: 1 << 63,
		Request: strings.Repeat("<", 128), Text: strings.Repeat("<", 512)}
	for _, v := range []Turn{hello, longest, {}} {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(v); err != nil {
			f.Fatal(err)
		}
		f.Add(b.Bytes())
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		got, err := Decode(bytes.NewReader(in))
		if err != nil {
			return
		}
		b, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := Decode(bytes.NewReader(b)); err != nil || again != got {
			t.Errorf("Decode(%q) = %+v, %v, want %+v", b, again, err, got)
		}
	})
}

func TestAsk(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("Ask followed a redirect with a %s", r.Method)
		_ = json.NewEncoder(w).Encode(hello)
	}))
	defer elsewhere.Close()
	for _, mode := range []string{"echo", "other text", "redirect", "other request", "busy"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				v, err := Decode(r.Body)
				if err != nil || v != hello || r.Method != http.MethodPost {
					t.Errorf("worker got %s %+v, %v", r.Method, v, err)
				}
				switch mode {
				case "other text":
					v.Text = "bye"
				case "redirect":
					http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
					return
				case "other request":
					v.Request = "stale"
				case "busy":
					http.Error(w, "busy", http.StatusServiceUnavailable)
					return
				}
				_ = json.NewEncoder(w).Encode(v)
			}))
			defer srv.Close()
			want := map[string]string{"echo": "hello", "other text": "bye"}[mode]
			got, err := Ask(t.Context(), srv.URL, hello)
			if got != want || (err == nil) != (want != "") {
				t.Errorf("Ask() = %q, %v, want %q", got, err, want)
			}
		})
	}
}

func TestAskURL(t *testing.T) {
	for _, base := range []string{"", "127.0.0.1:80", "ftp://127.0.0.1", "http://", "http://u@127.0.0.1", "http://127.0.0.1/a",
		"http://127.0.0.1?a=b", "http://127.0.0.1#a"} {
		if _, err := turnURL(base); err == nil {
			t.Errorf("turnURL(%q) accepted", base)
		}
	}
}

// The environment is read once per process, so no Setenv can show this.
func TestClientTakesNoProxy(t *testing.T) {
	if tr, ok := client.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Errorf("client with the transport %+v would use a proxy", client.Transport)
	}
}
