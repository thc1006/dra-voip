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

package binrpc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeCtl serves n requests on unix socket connections, one after
// another, and returns the socket's path and the requests; answer returns
// the bytes to write back.
func fakeCtl(t *testing.T, n int, answer func(cookie uint32, req []Value) []byte) (string, <-chan []Value) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ctl")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	// The test ends only once the goroutine has: it reads maxValues.
	t.Cleanup(func() { _ = l.Close(); <-done })
	reqs := make(chan []Value, n)
	go func() {
		defer close(done)
		for n > 0 {
			c, err := l.Accept()
			if err != nil {
				return
			}
			for ; n > 0; n-- {
				_, size, cookie, err := readHeader(c)
				if err != nil {
					break
				}
				body := make([]byte, size)
				if _, err := io.ReadFull(c, body); err != nil {
					break
				}
				req, _ := decodeBody(body)
				reqs <- req
				// A failed write fails the next read.
				_, _ = c.Write(answer(cookie, req))
			}
			_ = c.Close()
		}
	}()
	return path, reqs
}

// message is a reply or a fault of vals, written as ctl writes them.
func message(typ byte, cookie uint32, vals ...Value) []byte {
	var body []byte
	for _, v := range vals {
		body = appendValue(body, v)
	}
	return append(appendHeader(nil, typ, uint32(len(body)), cookie), body...)
}

// appendValue appends v, after its name if it has one.
func appendValue(b []byte, v Value) []byte {
	if v.Name != "" {
		b = appendStr(b, avp, v.Name)
	}
	switch v.Kind {
	case Int:
		return appendInt(b, v.Int)
	case Str:
		return appendStr(b, Str, v.Str)
	case Double:
		m := uint64(milli(v.Double))
		return appendUint(appendUint(append(b, 8<<4|byte(Double)), uint32(m>>32), 4), uint32(m), 4)
	}
	b = append(b, byte(Struct))
	for _, m := range v.Members {
		b = appendValue(b, m)
	}
	return append(b, structEnd)
}

// milli returns a long long that decodes as the double f. The float64 of
// the one Kamailio sent may be a step away from math.Round(f * 1000).
func milli(f float64) int64 {
	m := math.Round(f * 1000)
	for _, c := range []float64{m, math.Nextafter(m, math.Inf(-1)), math.Nextafter(m, math.Inf(1))} {
		i := int64(math.MaxInt64)
		if c < 1<<63 {
			i = int64(max(c, -1<<63))
		}
		if float64(i)/1000 == f {
			return i
		}
	}
	panic(fmt.Sprintf("no long long decodes as %v", f))
}

func dial(t *testing.T, path string) *Client {
	t.Helper()
	c, err := Dial(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestCall(t *testing.T) {
	uptime := Value{Kind: Struct, Members: []Value{
		{Kind: Str, Name: "now", Str: "Sat Dec 12 03:00:00 2026"},
		{Kind: Int, Name: "uptime", Int: 42},
	}}
	path, reqs := fakeCtl(t, 3, func(cookie uint32, req []Value) []byte {
		if req[0].Str == "htable.get" {
			return message(fault, cookie, Value{Kind: Int, Int: 500}, Value{Kind: Str, Str: "Key name doesn't exist in htable."})
		}
		return message(reply, cookie, uptime)
	})
	c := dial(t, path)
	for _, step := range []struct {
		method string
		params []any
		want   []Value
		fault  *Fault
	}{
		{"core.uptime", nil, []Value{uptime}, nil},
		{"htable.get", []any{"tok", "token"}, nil, &Fault{500, "Key name doesn't exist in htable."}},
		// A fault leaves the connection in use.
		{"htable.seti", []any{"admb", "s1", 0}, []Value{uptime}, nil},
	} {
		got, err := c.Call(t.Context(), step.method, step.params...)
		f, _ := errors.AsType[*Fault](err)
		if !reflect.DeepEqual(got, step.want) || !reflect.DeepEqual(f, step.fault) || f == nil && err != nil {
			t.Errorf("%s: got %+v, %v; want %+v, fault %v", step.method, got, err, step.want, step.fault)
		}
		if req := <-reqs; req[0].Str != step.method || len(req) != 1+len(step.params) {
			t.Errorf("%s: ctl read %+v", step.method, req)
		}
	}
}

func TestCallFails(t *testing.T) {
	for _, c := range []struct {
		name   string
		answer func(cookie uint32) []byte
		want   string
		is     error
	}{
		{"other cookie", func(cookie uint32) []byte { return message(reply, cookie+1) }, "reply to cookie 0x2, want 0x1", nil},
		{"too long", func(cookie uint32) []byte { return appendHeader(nil, reply, maxReply+1, cookie) }, "more than 67108864", ErrReplyTooLarge},
		{"cut short", func(cookie uint32) []byte { return appendHeader(nil, reply, 10, cookie)[:3] }, "unexpected EOF", nil},
		{"body cut short", func(cookie uint32) []byte { return append(appendHeader(nil, reply, 3, cookie), 0x10) }, "unexpected EOF", nil},
		{"bad body", func(cookie uint32) []byte { return append(appendHeader(nil, reply, 1, cookie), structEnd) }, "record 0x83", nil},
		{"request", func(cookie uint32) []byte { return message(request, cookie) }, "message type 0", nil},
		{"no reply", func(uint32) []byte { return nil }, "EOF", nil},
	} {
		path, _ := fakeCtl(t, 1, func(cookie uint32, _ []Value) []byte { return c.answer(cookie) })
		client := dial(t, path)
		_, err := client.Call(t.Context(), "core.uptime")
		if err == nil || !strings.Contains(err.Error(), c.want) || c.is != nil && !errors.Is(err, c.is) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
		if _, err := client.Call(t.Context(), "core.uptime"); err == nil || !strings.Contains(err.Error(), "connection closed after") {
			t.Errorf("%s: second call got %v, want it refused", c.name, err)
		}
	}
}

func TestCallTimesOut(t *testing.T) {
	for _, c := range []struct {
		name         string
		timeout, ctx time.Duration
		want         error
	}{
		{"own bound", 20 * time.Millisecond, time.Minute, os.ErrDeadlineExceeded},
		{"ctx", time.Minute, 20 * time.Millisecond, context.DeadlineExceeded},
	} {
		path, _ := fakeCtl(t, 1, func(uint32, []Value) []byte { <-t.Context().Done(); return nil })
		client := dial(t, path)
		client.timeout = c.timeout
		ctx, cancel := context.WithTimeout(t.Context(), c.ctx)
		_, err := client.Call(ctx, "core.uptime")
		cancel()
		if !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, err, c.want)
		}
	}
}

// dlg.list of 12,000 dialogs takes about 2,120 bytes for each when the two
// sides' SDP have 382.
func TestCallLongReply(t *testing.T) {
	dialogs := slices.Repeat([]Value{{Kind: Struct, Members: []Value{
		{Kind: Int, Name: "h_entry", Int: 1},
		{Kind: Str, Name: "call-id", Str: strings.Repeat("c", 2100)},
	}}}, 12000)
	path, _ := fakeCtl(t, 1, func(cookie uint32, _ []Value) []byte { return message(reply, cookie, dialogs...) })
	got, err := dial(t, path).Call(t.Context(), "dlg.list")
	if err != nil || !reflect.DeepEqual(got, dialogs) {
		t.Errorf("got %d values, %v; want %d dialogs", len(got), err, len(dialogs))
	}
}

// A call that cannot be sent leaves the connection in use.
func TestCallNotSent(t *testing.T) {
	path, reqs := fakeCtl(t, 1, func(cookie uint32, _ []Value) []byte { return message(reply, cookie) })
	c := dial(t, path)
	_, err := c.Call(t.Context(), "htable.seti", "admb", "s1", 1.5)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, ended := c.Call(ctx, "core.uptime")
	if _, next := c.Call(t.Context(), "dlg.list"); err == nil || !errors.Is(ended, context.Canceled) || next != nil || (<-reqs)[0].Str != "dlg.list" {
		t.Errorf("float parameter: %v; ended ctx: %v; next call: %v", err, ended, next)
	}
}
