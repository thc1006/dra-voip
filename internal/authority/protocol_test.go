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
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const testEpoch = "00112233445566778899aabbccddeeff"

// testDrainComplete is a v 2 ReportDrainComplete.
var testDrainComplete = Request{V: 2, Op: OpReportDrainComplete, Epoch: testEpoch, Seq: 7,
	Digest: strings.Repeat("ab", 32), Answer: "d6:result2:ok5:callslee"}

// fakeHandler answers OK, echoing the epoch or giving testEpoch, and
// keeps the v of AuthorizeStart.
type fakeHandler struct {
	ops []string
	v   int
}

func (h *fakeHandler) AuthorizeStart(_ context.Context, _ Caller, v int) Reply {
	h.ops, h.v = append(h.ops, OpAuthorizeStart), v
	return Reply{Result: OK, Epoch: testEpoch}
}

func (h *fakeHandler) ConfirmStart(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpConfirmStart)
	return Reply{Result: OK, Epoch: epoch}
}

func (h *fakeHandler) ReadyToRegister(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpReadyToRegister)
	return Reply{Result: OK, Epoch: epoch}
}

func (h *fakeHandler) RetireEpoch(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpRetireEpoch)
	return Reply{Result: OK, Epoch: epoch}
}

func (h *fakeHandler) ReportDraining(_ context.Context, _ Caller, epoch string) Reply {
	h.ops = append(h.ops, OpReportDraining)
	return Reply{Result: OK, Epoch: epoch}
}

func (h *fakeHandler) ReportDrainComplete(_ context.Context, _ Caller, req Request) Reply {
	h.ops = append(h.ops, OpReportDrainComplete)
	return Reply{Result: OK, Epoch: req.Epoch}
}

func (h *fakeHandler) ReportStats(_ context.Context, _ Caller, req Request) Reply {
	h.ops = append(h.ops, OpReportStats)
	return Reply{Result: OK, Epoch: req.Epoch}
}

// testStats is a v 2 ReportStats.
var testStats = Request{V: 2, Op: OpReportStats, Epoch: testEpoch, Stats: Stats{Unknown: 1, Writes: 2, WriteNs: 3, Syncs: 4, SyncNs: 5,
	RTP: &RTPStats{Packets: 6, Lost: 7, JitterMs: 8, JitterReports: 9}}}

func TestProtocolRoundTrip(t *testing.T) {
	for _, req := range []Request{
		{V: 1, Op: OpAuthorizeStart},
		{V: 1, Op: OpConfirmStart, Epoch: testEpoch},
		{V: 1, Op: OpRetireEpoch, Epoch: testEpoch},
		{V: 2, Op: OpAuthorizeStart},
		{V: 2, Op: OpReadyToRegister, Epoch: testEpoch},
		{V: 2, Op: OpReportDraining, Epoch: testEpoch},
		testDrainComplete,
		testStats,
		{V: 2, Op: OpReportStats, Epoch: testEpoch},
		{V: 2, Op: OpReportStats, Epoch: testEpoch, Stats: Stats{RTP: &RTPStats{}}},
	} {
		b := EncodeRequest(req)
		got, err := DecodeRequest(b[:len(b)-1])
		if err != nil || !reflect.DeepEqual(got, req) {
			t.Errorf("DecodeRequest(%q) = %+v, %v", b, got, err)
		}
	}
	for _, rep := range []Reply{
		{V: 1, Op: OpAuthorizeStart, Result: OK, Epoch: testEpoch},
		{V: 1, Op: OpConfirmStart, Result: NotPrepared, Detail: "block is Cooling"},
		{V: 1, Result: BadRequest, Detail: "no op"},
		{V: 2, Op: OpReportDraining, Result: OK, Epoch: testEpoch},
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
		`{"v":3,"op":"AuthorizeStart"}`,
		`{"v":1,"op":"ReadyToRegister","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportDraining"}`,
		`{"v":2,"op":"ConfirmStart","epoch":"` + testEpoch + `","seq":1}`,
		`{"v":2,"op":"ReportDraining","epoch":"` + testEpoch + `","answer":"x"}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `","seq":0}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `","seq":null}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `","answer":""}`,
		`{"v":1,"op":"AuthorizeStart","digest":""}`,
		`{"v":1,"op":"ReportStats","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportStats"}`,
		`{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","stats":{"lost":1}}`,
		`{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","stats":{"rtp":{"bytes":1}}}`,
		`{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","stats":{"unknown":-1}}`,
		`{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","seq":1}`,
		`{"v":2,"op":"ReportDraining","epoch":"` + testEpoch + `","stats":{}}`,
		`{"v":2,"op":"ReportDraining","epoch":"` + testEpoch + `","stats":null}`,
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
		`{"v":3,"op":"AuthorizeStart","result":"OK"}`,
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
		{`{"op":"ConfirmStart","epoch":"` + testEpoch + `"}`, OpConfirmStart},
		{`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `","x":1}`, OpConfirmStart},
		{`{"v":1,"op":"AuthorizeStart","op":"AuthorizeStart"}`, OpAuthorizeStart},
		{`{"v":1,"op":"ReportDraining","epoch":"` + testEpoch + `"}`, OpReportDraining},
		{`{"v":1,"op":"Drain"}`, ""},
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
		{V: 2, Op: OpReadyToRegister, Epoch: testEpoch},
		{V: 1, Op: OpRetireEpoch, Epoch: testEpoch},
		{V: 2, Op: OpReportDraining, Epoch: testEpoch},
		testDrainComplete,
		testStats,
	} {
		h := &fakeHandler{}
		b := EncodeRequest(req)
		got := answer(context.Background(), h, Caller{}, b[:len(b)-1])
		if got.V != req.V || got.Op != req.Op || got.Result != OK || len(h.ops) != 1 || h.ops[0] != req.Op {
			t.Errorf("answer(%+v) = %+v, handler saw %v", req, got, h.ops)
		}
	}
}

// A relay and a node of different releases read the same keys.
func TestReportStatsKeys(t *testing.T) {
	want := `{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","stats":{"unknown":1,"writes":2,"writeNs":3,"syncs":4,"syncNs":5,` +
		`"rtp":{"packets":6,"lost":7,"jitterMs":8,"jitterReports":9}}}` + "\n"
	if got := string(EncodeRequest(testStats)); got != want {
		t.Errorf("EncodeRequest(%+v) = %q, want %q", testStats, got, want)
	}
}

// A Handler that is no StatsReporter answers ReportStats with BadRequest.
func TestReportStatsNotServed(t *testing.T) {
	h := &fakeHandler{}
	b := EncodeRequest(testStats)
	got := answer(context.Background(), struct{ Handler }{h}, Caller{}, b[:len(b)-1])
	if got.V != 2 || got.Op != OpReportStats || got.Result != BadRequest || len(h.ops) != 0 {
		t.Errorf("answer(%+v) = %+v, handler saw %v; want BadRequest of v 2 and no call", testStats, got, h.ops)
	}
}

// A v 2 request gets a reply of v 2, and AuthorizeStart its v.
func TestVersion2Served(t *testing.T) {
	h := &fakeHandler{}
	if got := answer(context.Background(), h, Caller{}, []byte(`{"v":2,"op":"AuthorizeStart"}`)); got.V != 2 || got.Result != OK || h.v != 2 {
		t.Errorf("AuthorizeStart of v 2: reply %+v, handler saw v %d; want OK of v 2, v 2", got, h.v)
	}
}

// A drain report needs its sequence number, a lowercase SHA-256 digest
// and an answer of 1 to MaxAnswer bytes.
func TestDecodeDrainComplete(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Request)
		ok   bool
	}{
		{"valid", func(*Request) {}, true},
		{"longest answer", func(r *Request) { r.Answer = strings.Repeat("a", MaxAnswer) }, true},
		{"answer too long", func(r *Request) { r.Answer = strings.Repeat("a", MaxAnswer+1) }, false},
		{"no answer", func(r *Request) { r.Answer = "" }, false},
		{"no seq", func(r *Request) { r.Seq = 0 }, false},
		{"uppercase digest", func(r *Request) { r.Digest = strings.Repeat("AB", 32) }, false},
		{"short digest", func(r *Request) { r.Digest = r.Digest[2:] }, false},
		{"v 1", func(r *Request) { r.V = 1 }, false},
		{"tab in the answer", func(r *Request) { r.Answer = "a\tb" }, false},
		{"non-ASCII answer", func(r *Request) { r.Answer = "é" }, false},
	} {
		req := testDrainComplete
		c.edit(&req)
		b := EncodeRequest(req)
		if _, err := DecodeRequest(b[:len(b)-1]); (err == nil) != c.ok {
			t.Errorf("%s: DecodeRequest error %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// The longest answer fits a message whatever ASCII it holds, and decodes
// back as it was.
func TestDrainCompleteFits(t *testing.T) {
	for _, c := range []string{`"`, `\`, "<", "&", "~"} {
		req := testDrainComplete
		req.Answer = strings.Repeat(c, MaxAnswer)
		b := EncodeRequest(req)
		got, err := DecodeRequest(b[:len(b)-1])
		if len(b) > MaxMessage+1 || err != nil || got != req {
			t.Errorf("answer of %q: %d-byte line, %v; want at most %d bytes that decode back", c, len(b), err, MaxMessage+1)
		}
	}
}

// An epoch takes the ops of the protocol it was authorized under, and
// never those of v 2 under v 1.
func TestTakes(t *testing.T) {
	for _, c := range []struct {
		proto uint8
		op    string
		want  bool
	}{
		{1, OpConfirmStart, true},
		{1, OpRetireEpoch, true},
		{1, OpReadyToRegister, false},
		{1, OpReportDraining, false},
		{1, OpReportDrainComplete, false},
		{1, OpReportStats, false},
		{2, OpConfirmStart, true},
		{2, OpReportDrainComplete, true},
		{2, OpReportStats, true},
		{2, "Drain", false},
	} {
		if got := Takes(c.proto, c.op); got != c.want {
			t.Errorf("Takes(%d, %s) = %v, want %v", c.proto, c.op, got, c.want)
		}
	}
}

func TestPushRoundTrip(t *testing.T) {
	for _, p := range []Push{
		{V: 2, Push: PushDrainRequest, Epoch: testEpoch, DeadlineMs: 30000},
		{V: 2, Push: PushDrainRequest, Epoch: testEpoch},
		{V: 2, Push: PushDrainRequest, Epoch: testEpoch, DeadlineMs: MaxDeadlineMs},
		{V: 2, Push: PushRegistered, Epoch: testEpoch},
	} {
		b := EncodePush(p)
		got, err := DecodePush(b[:len(b)-1])
		if err != nil || got != p {
			t.Errorf("DecodePush(%q) = %+v, %v", b, got, err)
		}
		if r, err := DecodeReply(b[:len(b)-1]); err == nil {
			t.Errorf("DecodeReply(%q) = %+v, want an error", b, r)
		}
	}
	if got := string(EncodePush(Push{V: 2, Push: PushRegistered, Epoch: testEpoch})); got != `{"v":2,"push":"Registered","epoch":"`+testEpoch+`","deadlineMs":0}`+"\n" {
		t.Errorf("push %q", got)
	}
	reply := EncodeReply(Reply{V: 2, Op: OpReportDraining, Result: OK, Epoch: testEpoch})
	if p, err := DecodePush(reply[:len(reply)-1]); err == nil {
		t.Errorf("DecodePush(%q) = %+v, want an error", reply, p)
	}
}

func TestDecodePushStrict(t *testing.T) {
	for _, in := range []string{
		`{"v":1,"push":"Registered","epoch":"` + testEpoch + `"}`,
		`{"v":2,"push":"Drain","epoch":"` + testEpoch + `"}`,
		`{"v":2,"push":"Registered"}`,
		`{"v":2,"push":"Registered","epoch":"` + testEpoch + `","deadlineMs":5}`,
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `"}`,
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `","deadlineMs":-1}`,
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `","deadlineMs":9223372036855}`,
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `","deadlineMs":null}`,
		`{"v":2,"push":"Registered","epoch":"` + testEpoch + `","result":"OK"}`,
	} {
		if p, err := DecodePush([]byte(in)); err == nil {
			t.Errorf("DecodePush(%q) = %+v, want an error", in, p)
		}
	}
}

func FuzzDecodePush(f *testing.F) {
	for _, s := range []string{
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `","deadlineMs":30000}`,
		`{"v":2,"push":"Registered","epoch":"` + testEpoch + `"}`,
		`{"v":2,"push":"Registered","push":"DrainRequest","epoch":"` + testEpoch + `"}`,
		`{"v":2,"push":"DrainRequest","epoch":"` + testEpoch + `","deadlineMs":0}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := DecodePush(b)
		if err != nil {
			return
		}
		// A push that decodes encodes to a line that decodes the same.
		e := EncodePush(p)
		if got, err := DecodePush(e[:len(e)-1]); err != nil || got != p {
			t.Errorf("%q: re-decoded %+v, %v", e, got, err)
		}
	})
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

func FuzzDecodeReply(f *testing.F) {
	for _, s := range []string{
		`{"v":1,"op":"AuthorizeStart","result":"OK","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportDrainComplete","result":"Revoked","detail":"epoch retired"}`,
		`{"v":1,"op":"","result":"BadRequest","detail":"` + strings.Repeat("<", 700) + `"}`,
		`{"v":2,"result":"Unavailable","result":"OK"}`,
		`{"v":1,"op":"` + strings.Repeat("<", 700) + `","result":"OK"}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := DecodeReply(b)
		// The node replies with a known op or none.
		if err != nil || r.Op != "" && since[r.Op] == 0 {
			return
		}
		// EncodeReply may cut Detail when r does not fit MaxMessage, and
		// nothing else.
		e := EncodeReply(r)
		got, err := DecodeReply(e[:len(e)-1])
		cut := r
		if whole, _ := json.Marshal(r); len(whole) > MaxMessage {
			cut.Detail = got.Detail
		}
		if err != nil || got != cut || !strings.HasPrefix(r.Detail, got.Detail) {
			t.Errorf("%q: re-decoded %+v, %v", e, got, err)
		}
	})
}

func FuzzDecodeRequest(f *testing.F) {
	for _, s := range []string{
		`{"v":1,"op":"AuthorizeStart"}`,
		`{"v":1,"op":"ConfirmStart","epoch":"` + testEpoch + `"}`,
		`{"v":1,"op":"RetireEpoch","epoch":"` + testEpoch + `"}`,
		`{"v":1,"op":"AuthorizeStart","op":"x"}`,
		`{"v":2,"op":"ReadyToRegister","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportDrainComplete","epoch":"` + testEpoch + `","seq":7,"digest":"` + strings.Repeat("ab", 32) + `","answer":"d6:result2:oke"}`,
		`{"v":1,"op":"ReportDraining","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportDraining","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"Drain","epoch":"` + testEpoch + `"}`,
		`{"v":2,"op":"ReportStats","epoch":"` + testEpoch + `","stats":{"rtp":{}}}`,
		`{"v":2,"op":"ReportDraining","epoch":"` + testEpoch + `","detail":"` + strings.Repeat("x", MaxMessage) + `"}`,
		`{"v":2,"op":"ReportDrainComplete","epoch":"` + testEpoch + `","seq":1,"digest":"` + strings.Repeat("ab", 32) + `","answer":"` + strings.Repeat("<", 700) + `"}`,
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
		if got, err := DecodeRequest(e[:len(e)-1]); err != nil || !reflect.DeepEqual(got, req) {
			t.Errorf("%q: re-decoded %+v, %v", e, got, err)
		}
	})
}
