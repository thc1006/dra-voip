//go:build linux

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

package node

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

const (
	eoPath     = "/apis/dra.voip/v1alpha1/endpointownerships"
	answerDate = "Wed, 21 Oct 2015 07:28:00 GMT"
)

// apiServer serves one record at resourceVersion 7 and the watch events
// in watch; it records each request's method, path, query and body.
func apiServer(t *testing.T, noDate bool, watch ...string) (*External, *[]string) {
	t.Helper()
	var got []string
	eo := v1alpha1.EndpointOwnership{TypeMeta: metav1.TypeMeta{APIVersion: "dra.voip/v1alpha1", Kind: "EndpointOwnership"},
		ObjectMeta: metav1.ObjectMeta{Name: testRecord, ResourceVersion: "7"}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery+" "+string(b))
		w.Header().Set("Date", answerDate)
		if noDate {
			w.Header()["Date"] = nil
		}
		w.Header().Set("Content-Type", "application/json")
		var body any = &eo
		switch {
		case r.URL.Query().Get("watch") == "true":
			for _, ev := range watch {
				_, _ = io.WriteString(w, ev+"\n")
			}
			return
		case r.URL.Path == eoPath:
			body = v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{eo}}
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	x, err := NewExternal(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return x, &got
}

func TestExternalGetDate(t *testing.T) {
	x, _ := apiServer(t, false)
	eo, date, err := x.Get(t.Context(), testRecord)
	if err != nil || eo.ResourceVersion != "7" {
		t.Fatalf("Get = %+v, %v; want resourceVersion 7", eo, err)
	}
	if got := date.UTC().Format(http.TimeFormat); got != answerDate {
		t.Errorf("Date %s, want the answer's %s", got, answerDate)
	}
	x, _ = apiServer(t, true)
	if _, _, err := x.Get(t.Context(), testRecord); err == nil {
		t.Error("Get took an answer without a Date")
	}
}

func TestExternalUpdateStatusAtRV(t *testing.T) {
	x, got := apiServer(t, false)
	eo := &v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: testRecord, ResourceVersion: "9"}}
	if _, err := x.UpdateStatus(t.Context(), eo, "7"); err != nil {
		t.Fatal(err)
	}
	var sent v1alpha1.EndpointOwnership
	req := (*got)[0]
	want := "PUT " + eoPath + "/" + testRecord + "/status? "
	if len(req) < len(want) || req[:len(want)] != want || json.Unmarshal([]byte(req[len(want):]), &sent) != nil ||
		sent.ResourceVersion != "7" || eo.ResourceVersion != "9" {
		t.Errorf("request %q; want a PUT of the status at resourceVersion 7, the caller's copy at 9", req)
	}
}

// atOnce answers each request with an empty record and takes no time.
type atOnce struct{}

func (atOnce) RoundTrip(*http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	w.Header().Set("Date", answerDate)
	w.Header().Set("Content-Type", "application/json")
	_, err := w.WriteString(`{"apiVersion":"dra.voip/v1alpha1","kind":"EndpointOwnership"}`)
	return w.Result(), err
}

// TestExternalBurstCAS sends a CAS after the 66 other record requests a
// lab worker made in 11 s to cool four blocks and to prepare and start
// four relays. None may wait for the client's rate limiter, the only
// thing here that takes time on the bubble's clock.
func TestExternalBurstCAS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		x, err := NewExternal(&rest.Config{Host: "http://api.invalid", Transport: atOnce{}})
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		for range 66 {
			if _, _, err := x.Get(t.Context(), testRecord); err != nil {
				t.Fatal(err)
			}
		}
		eo := &v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: testRecord}}
		if _, err := x.UpdateStatus(t.Context(), eo, "7"); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d != 0 {
			t.Errorf("66 requests and a CAS waited %v, want no wait", d)
		}
	})
}

func TestExternalWatchOneRecord(t *testing.T) {
	ev := func(rv string) string {
		return `{"type":"MODIFIED","object":{"apiVersion":"dra.voip/v1alpha1","kind":"EndpointOwnership",` +
			`"metadata":{"name":"` + testRecord + `","resourceVersion":"` + rv + `"}}}`
	}
	x, got := apiServer(t, false, ev("8"), ev("9"))
	ch, err := x.Watch(t.Context(), testRecord, "7")
	if err != nil {
		t.Fatal(err)
	}
	var rvs []string
	for eo := range ch {
		rvs = append(rvs, eo.ResourceVersion)
	}
	if len(rvs) != 2 || rvs[0] != "8" || rvs[1] != "9" {
		t.Errorf("watched versions %q, want 8 and 9, then the end", rvs)
	}
	want := "GET " + eoPath + "?fieldSelector=metadata.name%3D" + testRecord + "&resourceVersion=7&watch=true "
	if (*got)[0] != want {
		t.Errorf("request %q, want %q", (*got)[0], want)
	}
}

func TestExternalWatchAll(t *testing.T) {
	x, got := apiServer(t, false)
	ch, err := x.Watch(t.Context(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if want := "GET " + eoPath + "?watch=true "; (*got)[0] != want {
		t.Errorf("request %q, want %q", (*got)[0], want)
	}
}

func TestExternalList(t *testing.T) {
	x, _ := apiServer(t, false)
	l, err := x.List(t.Context())
	if err != nil || len(l) != 1 || l[0].Name != testRecord {
		t.Errorf("List = %+v, %v; want the one record", l, err)
	}
}
