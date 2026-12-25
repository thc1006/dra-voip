//go:build upstream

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

package g711_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
)

const tableURL = "https://raw.githubusercontent.com/pjsip/pjproject/24abb0677caced2713848078e24611a7ce6d1692/pjmedia/src/pjmedia/alaw_ulaw_table.c"

var numRE = regexp.MustCompile(`-?(?:0[xX][0-9a-fA-F]+|[0-9]+)`)

// table returns the integer values of the named C array.
func table(t *testing.T, src, name string, n int) []int64 {
	t.Helper()
	_, rest, ok := strings.Cut(src, name+"[")
	if !ok {
		t.Fatalf("array %s not found", name)
	}
	_, rest, _ = strings.Cut(rest, "{")
	body, _, _ := strings.Cut(rest, "}")
	var out []int64
	for _, tok := range numRE.FindAllString(body, -1) {
		v, err := strconv.ParseInt(tok, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	if len(out) != n {
		t.Fatalf("%s: parsed %d values, want %d", name, len(out), n)
	}
	return out
}

// retryWaits are fetch's waits between its tries, 97 s in all.
var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second}

// maxRetryAfter bounds the wait that a reply's Retry-After asks for.
const maxRetryAfter = 30 * time.Second

// fetch returns the body of url. It tries again after a connection error, a
// 403, a 429 or a 5xx, and waits longer if the reply's Retry-After says so.
func fetch(t *testing.T, client *http.Client, url string) ([]byte, error) {
	t.Helper()
	for i := 0; ; i++ {
		b, after, again, err := get(t.Context(), client, url)
		if err == nil || !again || i == len(retryWaits) {
			return b, err
		}
		t.Logf("try %d: %v", i+1, err)
		time.Sleep(max(retryWaits[i], min(after, maxRetryAfter))) //nolint:forbidigo // retry interval
	}
}

// get also returns the reply's Retry-After, if it is in seconds, and whether
// a failed try may be made again.
func get(ctx context.Context, client *http.Client, url string) (b []byte, after time.Duration, again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, true, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		b, err = io.ReadAll(resp.Body)
		return b, 0, true, err
	}
	secs, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
	again = resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return nil, time.Duration(secs) * time.Second, again, fmt.Errorf("GET %s: %s", url, resp.Status)
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFetchRetries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replies []int // 0 is a connection error; the last one repeats
		after   string
		ok      bool
		tries   int
		took    time.Duration
	}{
		{"403", []int{403, 200}, "", true, 2, 2 * time.Second},
		{"429 and no connection", []int{429, 0, 200}, "", true, 3, 7 * time.Second},
		{"503 five times", []int{503, 503, 503, 503, 503, 200}, "", true, 6, 67 * time.Second},
		{"503 always", []int{503}, "", false, 7, 97 * time.Second},
		{"404", []int{404, 200}, "", false, 1, 0},
		{"Retry-After", []int{429, 200}, "20", true, 2, 20 * time.Second},
		{"short Retry-After", []int{429, 200}, "0", true, 2, 2 * time.Second},
		{"long Retry-After", []int{429, 200}, "3600", true, 2, maxRetryAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tries := 0
				client := &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
					code := tc.replies[min(tries, len(tc.replies)-1)]
					tries++
					if code == 0 {
						return nil, errors.New("connection reset")
					}
					return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{"Retry-After": {tc.after}},
						Body: io.NopCloser(strings.NewReader("table"))}, nil
				})}
				start := time.Now()
				b, err := fetch(t, client, "http://upstream.test/table")
				if (err == nil) != tc.ok || tc.ok && string(b) != "table" {
					t.Errorf("fetch = %q, %v; want ok %v", b, err, tc.ok)
				}
				if took := time.Since(start); tries != tc.tries || took != tc.took {
					t.Errorf("%d tries in %v, want %d in %v", tries, took, tc.tries, tc.took)
				}
			})
		})
	}
}

func TestUpstreamTables(t *testing.T) {
	b, err := fetch(t, &http.Client{Timeout: 30 * time.Second}, tableURL)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "alaw_ulaw_table.c")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	// Parse what is on disk, so the stored copy is the one tested.
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(saved)

	enc := table(t, src, "pjmedia_linear2ulaw_tab", 16384)
	bad := 0
	for i := -32768; i <= 32767; i++ {
		s := int16(i)
		if got, want := g711.EncodeULaw(s), byte(enc[(s>>2)&0x3FFF]); got != want {
			if bad++; bad <= 10 {
				t.Errorf("EncodeULaw(%d) = %#x, table has %#x", s, got, want)
			}
		}
	}
	if bad > 0 {
		t.Errorf("%d encode mismatches", bad)
	}

	dec := table(t, src, "pjmedia_ulaw2linear_tab", 256)
	for c := range 256 {
		if got := g711.DecodeULaw(byte(c)); int64(got) != dec[c] {
			t.Errorf("DecodeULaw(%#x) = %d, table has %d", c, got, dec[c])
		}
	}
}
