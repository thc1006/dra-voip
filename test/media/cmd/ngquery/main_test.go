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
	"context"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// relay answers NG requests on a loopback port: for each request it calls
// answer with the request and sends what it returns, if anything. It
// returns its address and the requests so far.
func relay(t *testing.T, answer func(n int, req []byte) [][]byte) (string, func() [][]byte) {
	t.Helper()
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	var mu sync.Mutex
	var reqs [][]byte
	go func() {
		buf := make([]byte, 65536)
		for n := 1; ; n++ {
			m, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			req := bytes.Clone(buf[:m])
			mu.Lock()
			reqs = append(reqs, req)
			mu.Unlock()
			for _, r := range answer(n, req) {
				_, _ = c.WriteTo(r, from)
			}
		}
	}()
	return c.LocalAddr().String(), func() [][]byte {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reqs)
	}
}

func cookie(req []byte) string {
	c, _, _ := strings.Cut(string(req), " ")
	return c
}

func TestQuery(t *testing.T) {
	addr, reqs := relay(t, func(_ int, req []byte) [][]byte {
		// A late reply to another request comes first.
		return [][]byte{[]byte("other d6:result2:oke"), []byte(cookie(req) + " d6:result2:ok7:createdi1ee")}
	})
	var out, errOut strings.Builder
	if code := run(context.Background(), []string{"-ng", addr, "-call-id", "abc@10.77.10.21"}, &out, &errOut); code != 0 {
		t.Fatalf("exit status %d, stderr %q", code, errOut.String())
	}
	got := reqs()[0]
	if want := " d7:call-id15:abc@10.77.10.217:command5:querye"; !strings.HasSuffix(string(got), want) || len(cookie(got)) == 0 {
		t.Errorf("request %q, want a cookie and%s", got, want)
	}
	if out.String() != "d6:result2:ok7:createdi1ee" {
		t.Errorf("stdout %q, want the reply's dictionary as sent", out.String())
	}
}

// A gate takes a query only with the call's from-tag and its dra-* keys.
func TestQueryKeys(t *testing.T) {
	addr, reqs := relay(t, func(_ int, req []byte) [][]byte { return [][]byte{[]byte(cookie(req) + " d6:result2:oke")} })
	args := []string{"-ng", addr, "-call-id", "c1", "-key", "from-tag=f1", "-key", "dra-proto=2", "-key", "dra-request-id=q-1"}
	if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 0 {
		t.Fatalf("exit status %d", code)
	}
	if got, want := string(reqs()[0]), " d7:call-id2:c17:command5:query9:dra-proto1:214:dra-request-id3:q-18:from-tag2:f1e"; !strings.HasSuffix(got, want) {
		t.Errorf("request %q, want its keys sorted:%s", got, want)
	}
}

func TestQueryRetries(t *testing.T) {
	// The first request is lost; the retry has the same cookie.
	addr, reqs := relay(t, func(n int, req []byte) [][]byte {
		if n == 1 {
			return nil
		}
		return [][]byte{[]byte(cookie(req) + " d6:result2:oke")}
	})
	var out strings.Builder
	if code := run(context.Background(), []string{"-ng", addr, "-call-id", "x", "-timeout", "200ms"}, &out, &strings.Builder{}); code != 0 || out.String() != "d6:result2:oke" {
		t.Fatalf("exit status %d, stdout %q", code, out.String())
	}
	if r := reqs(); len(r) != 2 || cookie(r[0]) != cookie(r[1]) {
		t.Errorf("requests %q, want two with one cookie", r)
	}
}

func TestQueryNoAnswer(t *testing.T) {
	addr, _ := relay(t, func(int, []byte) [][]byte { return nil })
	start := time.Now()
	var errOut strings.Builder
	if code := run(context.Background(), []string{"-ng", addr, "-call-id", "x", "-timeout", "50ms"}, &strings.Builder{}, &errOut); code != 1 {
		t.Errorf("exit status %d, stderr %q; want 1", code, errOut.String())
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("gave up after %v", d)
	}
}

func TestQueryUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"-ng", "127.0.0.1:1"}, {"-call-id", "x"}, {"-ng", "nohost", "-call-id", "x"},
		{"-ng", "127.0.0.1:1", "-call-id", "x", "extra"}, {"-ng", "127.0.0.1:1", "-call-id", "x", "-timeout", "0s"},
		{"-ng", "127.0.0.1:1", "-call-id", "x", "-key", "from-tag"}, {"-ng", "127.0.0.1:1", "-call-id", "x", "-key", "command=offer"},
		{"-ng", "127.0.0.1:1", "-call-id", "x", "-key", "a=1", "-key", "a=2"},
		{"-ng", "127.0.0.1:1", "-call-id", "x", "-key", "call-id=y"}, {"-ng", "127.0.0.1:1", "-call-id", "x", "-key", "=y"}} {
		if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("ngquery %q: exit status %d, want 2", args, code)
		}
	}
}
