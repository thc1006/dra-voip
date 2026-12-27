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

// Package authority serves the node socket a relay calls to start.
package authority

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
)

// MaxMessage bounds a message, not counting its LF.
const MaxMessage = 4096

// MaxAnswer bounds the RTPengine answer a ReportDrainComplete carries, in
// printable ASCII, which JSON writes in at most two bytes a character.
const MaxAnswer = 1024

// RelayUID is the user and group a relay runs as.
const RelayUID = 10001

// RequestTimeout bounds a request, not a connection, which the relay holds.
const RequestTimeout = 25 * time.Second

// Ops of v 1.
const (
	OpAuthorizeStart = "AuthorizeStart"
	OpConfirmStart   = "ConfirmStart"
	OpRetireEpoch    = "RetireEpoch"
)

// Ops that v 2 adds.
const (
	OpReadyToRegister     = "ReadyToRegister"
	OpReportDraining      = "ReportDraining"
	OpReportDrainComplete = "ReportDrainComplete"
	OpReportStats         = "ReportStats"
)

// since is the first v of each op.
var since = map[string]int{OpAuthorizeStart: 1, OpConfirmStart: 1, OpRetireEpoch: 1,
	OpReadyToRegister: 2, OpReportDraining: 2, OpReportDrainComplete: 2, OpReportStats: 2}

// Takes reports whether an epoch authorized under protocol proto takes op.
// An epoch of v 1 never takes an op of v 2, whatever v asks for it.
func Takes(proto uint8, op string) bool {
	v, ok := since[op]
	return ok && v <= int(proto)
}

// Results: OK or a reason code.
const (
	OK                = "OK"
	CallerRejected    = "CallerRejected"
	AlreadyAuthorized = "AlreadyAuthorized"
	Revoked           = "Revoked"
	NotPrepared       = "NotPrepared"
	Retired           = "Retired"
	SocketConflict    = "SocketConflict"
	Unavailable       = "Unavailable"
	BadRequest        = "BadRequest"
)

var results = []string{OK, CallerRejected, AlreadyAuthorized, Revoked, NotPrepared, Retired, SocketConflict, Unavailable, BadRequest}

// Retryable reports whether a relay may retry after code.
func Retryable(code string) bool { return code == Unavailable }

// Request is a message from the relay. AuthorizeStart has no epoch; the
// other ops name one. ReportDrainComplete alone carries the sequence
// number and SHA-256 digest of the journal's archive record, and
// RTPengine's answer to the barrier's last list; ReportStats alone
// carries Stats.
type Request struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	Epoch  string `json:"epoch,omitempty"`
	Seq    uint64 `json:"seq,omitempty"`
	Digest string `json:"digest,omitempty"`
	Answer string `json:"answer,omitempty"`
	Stats  Stats  `json:"stats,omitzero"`
}

// Stats are the epoch's totals so far: the gate's requests whose outcome
// was unknown, and its journal's writes and syncs with their time. RTP
// is nil from a relay that does not report it, not from one with no call.
type Stats struct {
	Unknown uint64 `json:"unknown,omitzero"`
	Writes  uint64 `json:"writes,omitzero"`
	WriteNs uint64 `json:"writeNs,omitzero"`
	Syncs   uint64 `json:"syncs,omitzero"`
	SyncNs  uint64 `json:"syncNs,omitzero"`

	RTP *RTPStats `json:"rtp,omitzero"`
}

// RTPStats are the RTP figures of the epoch's ended calls. JitterMs is a
// sum over JitterReports.
type RTPStats struct {
	Packets       uint64 `json:"packets,omitzero"`
	Lost          uint64 `json:"lost,omitzero"`
	JitterMs      uint64 `json:"jitterMs,omitzero"`
	JitterReports uint64 `json:"jitterReports,omitzero"`
}

// Reply answers a Request with its op.
type Reply struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	Result string `json:"result"`
	Epoch  string `json:"epoch,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Pushes of v 2: messages the node sends the relay on its own.
const (
	PushDrainRequest = "DrainRequest"
	PushRegistered   = "Registered"
)

// Push is a message from the node that answers no request. DrainRequest
// asks the relay of the epoch to drain within DeadlineMs of its receipt,
// 0 once the deadline has passed; Registered says Kamailio has the
// epoch's set, and its DeadlineMs is 0. A Push has no op or result and a
// Reply no push, so a line decodes as only one of them.
type Push struct {
	V          int    `json:"v"`
	Push       string `json:"push"`
	Epoch      string `json:"epoch"`
	DeadlineMs int64  `json:"deadlineMs"`
}

// MaxDeadlineMs is the longest DeadlineMs, the most a time.Duration holds.
const MaxDeadlineMs = math.MaxInt64 / int64(time.Millisecond)

// EncodePush returns p as one line.
func EncodePush(p Push) []byte {
	b, _ := json.Marshal(p)
	return append(b, '\n')
}

// DecodePush decodes a line without its LF.
func DecodePush(b []byte) (Push, error) {
	var p Push
	if err := decode(b, &p); err != nil {
		return Push{}, err
	}
	// An absent or null deadline would decode as one that has passed.
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(b, &raw)
	d, ok := raw["deadlineMs"]
	switch {
	case p.V != 2 || p.Push != PushDrainRequest && p.Push != PushRegistered:
		return Push{}, fmt.Errorf("push %.40q of v %d", p.Push, p.V)
	case p.Push == PushDrainRequest && (!ok || string(d) == "null" || p.DeadlineMs < 0 || p.DeadlineMs > MaxDeadlineMs),
		p.Push == PushRegistered && p.DeadlineMs != 0:
		return Push{}, fmt.Errorf("%s with deadline %d ms", p.Push, p.DeadlineMs)
	}
	if _, err := ids.ParseEpochID(p.Epoch); err != nil {
		return Push{}, err
	}
	return p, nil
}

// Caller is the process at the other end of a connection.
type Caller struct {
	Pidfd int // valid while the connection is open
	PID   int
}

// Handler answers the requests that come to one claim's socket. The v
// of AuthorizeStart is the protocol of the epoch it starts.
type Handler interface {
	AuthorizeStart(ctx context.Context, c Caller, v int) Reply
	ConfirmStart(ctx context.Context, c Caller, epoch string) Reply
	ReadyToRegister(ctx context.Context, c Caller, epoch string) Reply
	RetireEpoch(ctx context.Context, c Caller, epoch string) Reply
	ReportDraining(ctx context.Context, c Caller, epoch string) Reply
	ReportDrainComplete(ctx context.Context, c Caller, req Request) Reply
}

// CallerChecker is a Handler that checks the caller of each request
// before any of its ops runs, so that a refused caller costs no write.
type CallerChecker interface {
	CheckCaller(c Caller) error
}

// StatsReporter is a Handler that takes ReportStats; a Handler without
// it answers BadRequest.
type StatsReporter interface {
	ReportStats(ctx context.Context, c Caller, req Request) Reply
}

// Pusher is a Handler that pushes: Pushes returns what is due to a caller
// as it connects.
type Pusher interface {
	Pushes(c Caller) []Push
}

// EncodeRequest returns r as one line.
func EncodeRequest(r Request) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	// HTML escapes would write each < of an answer in six bytes.
	e.SetEscapeHTML(false)
	_ = e.Encode(r)
	return b.Bytes()
}

// EncodeReply returns r as one line, with Detail cut to fit MaxMessage.
func EncodeReply(r Reply) []byte {
	for {
		b, _ := json.Marshal(r)
		if len(b) <= MaxMessage || r.Detail == "" {
			return append(b, '\n')
		}
		n := max(len(r.Detail)-(len(b)-MaxMessage), 0)
		for n > 0 && !utf8.RuneStart(r.Detail[n]) {
			n--
		}
		r.Detail = r.Detail[:n]
	}
}

// decode is files.DecodeStrict within MaxMessage.
func decode(b []byte, v any) error {
	if len(b) > MaxMessage {
		return fmt.Errorf("message of %d bytes is over %d", len(b), MaxMessage)
	}
	return files.DecodeStrict(b, v)
}

// DecodeRequest decodes a line without its LF. On an error after the op
// is known, the returned Request has the op, for the reply.
func DecodeRequest(b []byte) (Request, error) {
	var r Request
	err := decode(b, &r)
	if since[r.Op] == 0 {
		return Request{}, cmp.Or(err, fmt.Errorf("unknown op %.40q", r.Op))
	}
	op := Request{Op: r.Op}
	digest, derr := hex.DecodeString(r.Digest)
	switch {
	case err != nil:
		return op, err
	case r.V != 1 && r.V != 2:
		return op, fmt.Errorf("unknown v %d", r.V)
	case r.V < since[r.Op]:
		return op, fmt.Errorf("%s of v %d", r.Op, r.V)
	case (r.Op == OpAuthorizeStart) != (r.Epoch == ""):
		return op, fmt.Errorf("%s with epoch %.40q", r.Op, r.Epoch)
	case r.Op == OpReportDrainComplete && (r.Seq == 0 || derr != nil || len(digest) != sha256.Size || r.Digest != strings.ToLower(r.Digest) ||
		r.Answer == "" || len(r.Answer) > MaxAnswer || strings.IndexFunc(r.Answer, func(c rune) bool { return c < ' ' || c > '~' }) >= 0):
		return op, fmt.Errorf("drain report of seq %d, digest %.70q, %d-byte answer", r.Seq, r.Digest, len(r.Answer))
	case r.Op != OpReportDrainComplete && has(b, "seq", "digest", "answer"):
		// Their zero values, or null, decode as if they were absent.
		return op, fmt.Errorf("%s with a drain report", r.Op)
	case r.Op != OpReportStats && has(b, "stats"):
		return op, fmt.Errorf("%s with stats", r.Op)
	}
	if r.Epoch != "" {
		if _, err := ids.ParseEpochID(r.Epoch); err != nil {
			return op, err
		}
	}
	return r, nil
}

// has reports whether b, a JSON object that decoded, has any of the keys.
func has(b []byte, keys ...string) bool {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return slices.ContainsFunc(keys, func(k string) bool { _, ok := m[k]; return ok })
}

// DecodeReply decodes a line without its LF.
func DecodeReply(b []byte) (Reply, error) {
	var r Reply
	if err := decode(b, &r); err != nil {
		return Reply{}, err
	}
	if r.V != 1 && r.V != 2 || !slices.Contains(results, r.Result) {
		return Reply{}, fmt.Errorf("reply v %d, result %.40q", r.V, r.Result)
	}
	if r.Epoch != "" {
		if _, err := ids.ParseEpochID(r.Epoch); err != nil {
			return Reply{}, err
		}
	}
	return r, nil
}

// answer returns the reply to the line b: h's for a request, unless h
// refuses its caller, and BadRequest for anything else. The reply has the
// request's v and op, if known, and v 1 otherwise.
func answer(ctx context.Context, h Handler, c Caller, b []byte) Reply {
	req, err := DecodeRequest(b)
	var refused error
	if ck, ok := h.(CallerChecker); ok && err == nil {
		refused = ck.CheckCaller(c)
	}
	sr, reports := h.(StatsReporter)
	var r Reply
	switch {
	case err != nil:
		r = Reply{Result: BadRequest, Detail: err.Error()}
	case refused != nil:
		r = Reply{Result: CallerRejected, Detail: refused.Error()}
	case req.Op == OpAuthorizeStart:
		r = h.AuthorizeStart(ctx, c, req.V)
	case req.Op == OpConfirmStart:
		r = h.ConfirmStart(ctx, c, req.Epoch)
	case req.Op == OpReadyToRegister:
		r = h.ReadyToRegister(ctx, c, req.Epoch)
	case req.Op == OpRetireEpoch:
		r = h.RetireEpoch(ctx, c, req.Epoch)
	case req.Op == OpReportDraining:
		r = h.ReportDraining(ctx, c, req.Epoch)
	case req.Op == OpReportDrainComplete:
		r = h.ReportDrainComplete(ctx, c, req)
	case req.Op == OpReportStats && reports:
		r = sr.ReportStats(ctx, c, req)
	default:
		r = Reply{Result: BadRequest, Detail: req.Op + " is not served"}
	}
	r.V, r.Op = cmp.Or(req.V, 1), req.Op
	return r
}
