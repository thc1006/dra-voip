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

package authority

import (
	"context"
	"strings"
	"testing"
)

const testEpoch = "00112233445566778899aabbccddeeff"

// fakeHandler answers OK, echoing the epoch or giving testEpoch.
type fakeHandler struct{ ops []string }

func (h *fakeHandler) AuthorizeStart(_ context.Context, _ Caller) Reply {
	h.ops = append(h.ops, OpAuthorizeStart)
	return Reply{Result: OK, Epoch: testEpoch}
}

func (h *fakeHandler) ConfirmStart(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpConfirmStart)
	return Reply{Result: OK, Epoch: epoch}
}

func (h *fakeHandler) RetireEpoch(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpRetireEpoch)
	return Reply{Result: OK, Epoch: epoch}
}

func TestProtocolRoundTrip(t *testing.T) {
	for _, req := range []Request{
		{V: 1, Op: OpAuthorizeStart},
		{V: 1, Op: OpConfirmStart, Epoch: testEpoch},
		{V: 1, Op: OpRetireEpoch, Epoch: testEpoch},
	} {
		b := EncodeRequest(req)
		got, err := DecodeRequest(b[:len(b)-1])
		if err != nil || got != req {
			t.Errorf("DecodeRequest(%q) = %+v, %v", b, got, err)
		}
	}
	for _, rep := range []Reply{
		{V: 1, Op: OpAuthorizeStart, Result: OK, Epoch: testEpoch},
		{V: 1, Op: OpConfirmStart, Result: NotPrepared, Detail: "block is Cooling"},
		{V: 1, Result: BadRequest, Detail: "no op"},
	} {
		b := EncodeReply(rep)
		got, err := DecodeReply(b[:len(b)-1])
		if err != nil || got != rep {
			t.Errorf("DecodeReply(%q) = %+v, %v", b, got, err)
		}
	}
	if got := string(EncodeRequest(Request{V: 1, Op: OpAuthorizeStart})); got != `{"v":1,"op":"AuthorizeStart"}`+"\n" {
		t.Errorf("request %q", got)
	}
}

func TestDecodeRequestStrict(t *testing.T) {
	for _, in := range []string{
		`{"v":1,"op":"AuthorizeStart","x":1}`,
		`{"v":1,"op":"AuthorizeStart","op":"AuthorizeStart"}`,
		`{"v":1,"Op":"AuthorizeStart"}`,
		"{\"v\":1,\"op\":\"Authorize\xffStart\"}",
		`{"v":1,"op":"AuthorizeStart"} {}`,
		`{"v":1.0,"op":"AuthorizeStart"}`,
		`{"v":1,"op":"AuthorizeStart","epoch":"` + testEpoch + `"}`,
		`{"v":1,"op":"ConfirmStart"}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + strings.ToUpper(testEpoch) + `"}`,
		`{"v":1,"op":"RetireEpoch","epoch":"` + testEpoch[1:] + `"}`,
		`[]`,
		``,
	} {
		if _, err := DecodeRequest([]byte(in)); err == nil {
			t.Errorf("DecodeRequest(%q) = nil error", in)
		}
	}
}

func TestDecodeRequestTooLong(t *testing.T) {
	pad := strings.Repeat(" ", MaxMessage-len(`{"v":1,"op":"AuthorizeStart"}`))
	ok := `{"v":1,"op":"AuthorizeStart"` + pad + `}`
	if _, err := DecodeRequest([]byte(ok)); err != nil {
		t.Errorf("%d bytes: %v", len(ok), err)
	}
	if _, err := DecodeRequest([]byte(ok + " ")); err == nil {
		t.Errorf("%d bytes decoded", len(ok)+1)
	}
}

func TestDecodeReplyStrict(t *testing.T) {
	for _, in := range []string{
		"{\"v\":1,\"op\":\"AuthorizeStart\",\"result\":\"Unavailable\",\"detail\":\"a\xffb\"}",
		`{"v":1,"op":"AuthorizeStart","result":"Maybe"}`,
		`{"v":2,"op":"AuthorizeStart","result":"OK"}`,
		`{"v":1,"op":"AuthorizeStart","result":"OK","epoch":"xyz"}`,
		`{"v":1,"op":"AuthorizeStart","result":"OK","x":1}`,
	} {
		if _, err := DecodeReply([]byte(in)); err == nil {
			t.Errorf("DecodeReply(%q) = nil error", in)
		}
	}
}

func TestUnknownVersionOrOpBadRequest(t *testing.T) {
	for _, c := range []struct{ in, op string }{
		{`{"v":2,"op":"AuthorizeStart"}`, OpAuthorizeStart},
		{`{"op":"ConfirmStart","epoch":"` + testEpoch + `"}`, OpConfirmStart},
		{`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `","x":1}`, OpConfirmStart},
		{`{"v":1,"op":"AuthorizeStart","op":"AuthorizeStart"}`, OpAuthorizeStart},
		{`{"v":1,"op":"ReportDraining"}`, ""},
		{`{"v":1}`, ""},
		{`not json`, ""},
		{strings.Repeat("x", MaxMessage+1), ""},
	} {
		h := &fakeHandler{}
		got := answer(context.Background(), h, Caller{}, []byte(c.in))
		if got.V != 1 || got.Op != c.op || got.Result != BadRequest || got.Detail == "" {
			t.Errorf("answer(%.40q) = %+v, want BadRequest for op %q with a detail", c.in, got, c.op)
		}
		if len(h.ops) != 0 {
			t.Errorf("answer(%.40q) called the handler: %v", c.in, h.ops)
		}
	}
}

func TestReplyEchoesOp(t *testing.T) {
	for _, req := range []Request{
		{V: 1, Op: OpAuthorizeStart},
		{V: 1, Op: OpConfirmStart, Epoch: testEpoch},
		{V: 1, Op: OpRetireEpoch, Epoch: testEpoch},
	} {
		h := &fakeHandler{}
		b := EncodeRequest(req)
		got := answer(context.Background(), h, Caller{}, b[:len(b)-1])
		if got.V != 1 || got.Op != req.Op || got.Result != OK || len(h.ops) != 1 || h.ops[0] != req.Op {
			t.Errorf("answer(%+v) = %+v, handler saw %v", req, got, h.ops)
		}
	}
}

func TestRetryable(t *testing.T) {
	for _, code := range []string{CallerRejected, AlreadyAuthorized, Revoked, NotPrepared, Retired, SocketConflict, BadRequest, OK} {
		if Retryable(code) {
			t.Errorf("Retryable(%s)", code)
		}
	}
	if !Retryable(Unavailable) {
		t.Error("Unavailable is not retryable")
	}
}

func TestReplyDetailCapped(t *testing.T) {
	// The offsets make the cut fall on each byte of a three-byte rune.
	for _, d := range []string{strings.Repeat("a", MaxMessage),
		strings.Repeat("€", MaxMessage), "a" + strings.Repeat("€", MaxMessage), "aa" + strings.Repeat("€", MaxMessage)} {
		b := EncodeReply(Reply{V: 1, Op: OpAuthorizeStart, Result: Unavailable, Detail: d})
		if len(b) > MaxMessage+1 {
			t.Errorf("reply is %d bytes", len(b))
		}
		got, err := DecodeReply(b[:len(b)-1])
		if err != nil || got.Detail == "" || !strings.HasPrefix(d, got.Detail) {
			t.Errorf("detail %.20q..., %v; want a prefix of the detail", got.Detail, err)
		}
	}
}

func FuzzDecodeRequest(f *testing.F) {
	for _, s := range []string{
		`{"v":1,"op":"AuthorizeStart"}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `"}`,
		`{"v":1,"op":"RetireEpoch","epoch":"` + testEpoch + `"}`,
		`{"v":1,"op":"AuthorizeStart","op":"x"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		req, err := DecodeRequest(b)
		if err != nil {
			return
		}
		// A request that decodes encodes to a line that decodes the same.
		e := EncodeRequest(req)
		if got, err := DecodeRequest(e[:len(e)-1]); err != nil || got != req {
			t.Errorf("%q: re-decoded %+v, %v", e, got, err)
		}
	})
}
