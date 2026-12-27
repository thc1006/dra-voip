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
	"crypto/sha256"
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
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/thc1006/dra-voip/test/media/g711"
)

// tableURLs hold the same file: GitHub's copy, and a CDN's for when GitHub
// refuses the download.
var tableURLs = []string{
	"https://raw.githubusercontent.com/pjsip/pjproject/24abb0677caced2713848078e24611a7ce6d1692/pjmedia/src/pjmedia/alaw_ulaw_table.c",
	"https://cdn.jsdelivr.net/gh/pjsip/pjproject@24abb0677caced2713848078e24611a7ce6d1692/pjmedia/src/pjmedia/alaw_ulaw_table.c",
}

const tableSHA256 = "f260b1c4052592b45f04fb3b2ff6fc3f9b80fbe3b492b9dc50a2c4f2563dc973"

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

// retryWaits are fetch's waits between its tries, 17 s in all.
var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second, 10 * time.Second}

// maxRetryAfter bounds the wait that a reply's Retry-After asks for.
const maxRetryAfter = 10 * time.Second

// fetch returns the first body it gets from urls, which must have the given
// SHA-256. If every url fails, it tries them all again after a connection
// error, a 403, a 429 or a 5xx, and waits longer if a Retry-After says so.
func fetch(t *testing.T, client *http.Client, sum string, urls ...string) ([]byte, error) {
	t.Helper()
	for i := 0; ; i++ {
		var errs []error
		var wait time.Duration
		retry := false
		for _, url := range urls {
			b, after, again, err := get(t.Context(), client, url)
			if err == nil {
				if got := fmt.Sprintf("%x", sha256.Sum256(b)); got != sum {
					return nil, fmt.Errorf("GET %s: SHA-256 is %s, want %s", url, got, sum)
				}
				return b, nil
			}
			t.Logf("try %d: %v", i+1, err)
			errs = append(errs, err)
			wait = max(wait, after)
			retry = retry || again
		}
		if !retry || i == len(retryWaits) {
			return nil, errors.Join(errs...)
		}
		time.Sleep(max(retryWaits[i], min(wait, maxRetryAfter))) //nolint:forbidigo // retry interval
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

func sumOf(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func TestFetchRetries(t *testing.T) {
	const noReply, cutShort = 0, 1 // a connection error, and a 200 whose body ends early
	for _, tc := range []struct {
		name    string
		replies []int // the last one repeats
		after   string
		ok      bool
		tries   int
		took    time.Duration
	}{
		{"403", []int{403, 200}, "", true, 2, 2 * time.Second},
		{"429 and no connection", []int{429, noReply, 200}, "", true, 3, 7 * time.Second},
		{"body cut short", []int{cutShort, 200}, "", true, 2, 2 * time.Second},
		{"500, 502 and 503", []int{500, 502, 503, 200}, "", true, 4, 17 * time.Second},
		{"503 always", []int{503}, "", false, 4, 17 * time.Second},
		{"404", []int{404, 200}, "", false, 1, 0},
		{"Retry-After", []int{429, 200}, "8", true, 2, 8 * time.Second},
		{"short Retry-After", []int{429, 200}, "0", true, 2, 2 * time.Second},
		{"long Retry-After", []int{429, 200}, "3600", true, 2, maxRetryAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tries := 0
				client := &http.Client{Transport: roundTripper(func(*http.Request) (*http.Response, error) {
					code := tc.replies[min(tries, len(tc.replies)-1)]
					tries++
					var body io.Reader = strings.NewReader("table")
					switch code {
					case noReply:
						return nil, errors.New("connection reset")
					case cutShort:
						code, body = http.StatusOK, io.MultiReader(strings.NewReader("tab"), iotest.ErrReader(io.ErrUnexpectedEOF))
					}
					return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{"Retry-After": {tc.after}},
						Body: io.NopCloser(body)}, nil
				})}
				start := time.Now()
				b, err := fetch(t, client, sumOf("table"), "http://upstream.test/table")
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

func TestFetchSources(t *testing.T) {
	const bad = "not the table"
	for _, tc := range []struct {
		name          string
		first, second []string // each try's body, or "" for a 403; the last one repeats
		asked         string
		took          time.Duration
		err           string
	}{
		{"first", []string{"table"}, []string{bad}, "a", 0, ""},
		{"second", []string{""}, []string{"table"}, "ab", 0, ""},
		{"second at the next try", []string{""}, []string{"", "table"}, "abab", 2 * time.Second, ""},
		{"wrong first", []string{bad}, []string{"table"}, "a", 0, "http://a/: SHA-256 is " + sumOf(bad)},
		{"wrong second", []string{""}, []string{bad}, "ab", 0, "http://b/: SHA-256 is " + sumOf(bad)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				asked := ""
				client := &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
					bodies := map[string][]string{"a": tc.first, "b": tc.second}[r.URL.Host]
					body := bodies[min(strings.Count(asked, r.URL.Host), len(bodies)-1)]
					asked += r.URL.Host
					code := http.StatusOK
					if body == "" {
						code = http.StatusForbidden
					}
					return &http.Response{StatusCode: code, Status: http.StatusText(code), Body: io.NopCloser(strings.NewReader(body))}, nil
				})}
				start := time.Now()
				b, err := fetch(t, client, sumOf("table"), "http://a/", "http://b/")
				switch {
				case tc.err == "" && (err != nil || string(b) != "table"):
					t.Errorf("fetch = %q, %v", b, err)
				case tc.err != "" && (err == nil || b != nil || !strings.Contains(err.Error(), tc.err)):
					t.Errorf("fetch = %q, %v; want %q", b, err, tc.err)
				}
				if took := time.Since(start); asked != tc.asked || took != tc.took {
					t.Errorf("asked %q in %v, want %q in %v", asked, took, tc.asked, tc.took)
				}
			})
		})
	}
}

func TestUpstreamTables(t *testing.T) {
	b, err := fetch(t, &http.Client{Timeout: 15 * time.Second}, tableSHA256, tableURLs...)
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

	for _, law := range []struct {
		name   string
		encode func(int16) byte
		decode func(byte) int16
	}{{"ulaw", g711.EncodeULaw, g711.DecodeULaw}, {"alaw", g711.EncodeALaw, g711.DecodeALaw}} {
		enc := table(t, src, "pjmedia_linear2"+law.name+"_tab", 16384)
		bad := 0
		for i := -32768; i <= 32767; i++ {
			s := int16(i)
			if got, want := law.encode(s), byte(enc[(s>>2)&0x3FFF]); got != want {
				if bad++; bad <= 10 {
					t.Errorf("%s: %d encodes to %#x, table has %#x", law.name, s, got, want)
				}
			}
		}
		if bad > 0 {
			t.Errorf("%s: %d encode mismatches", law.name, bad)
		}

		dec := table(t, src, "pjmedia_"+law.name+"2linear_tab", 256)
		for c := range 256 {
			if got := law.decode(byte(c)); int64(got) != dec[c] {
				t.Errorf("%s: %#x decodes to %d, table has %d", law.name, c, got, dec[c])
			}
		}
	}
}
