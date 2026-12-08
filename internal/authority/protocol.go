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
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
)

// MaxMessage bounds a message of v 1, not counting its LF.
const MaxMessage = 4096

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
// other ops name one.
type Request struct {
	V     int    `json:"v"`
	Op    string `json:"op"`
	Epoch string `json:"epoch,omitempty"`
}

// Reply answers a Request with its op.
type Reply struct {
	V      int    `json:"v"`
	Op     string `json:"op"`
	Result string `json:"result"`
	Epoch  string `json:"epoch,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Caller is the process at the other end of a connection.
type Caller struct {
	Pidfd int // valid while the connection is open
	PID   int
}

// Handler answers the requests that come to one claim's socket.
type Handler interface {
	AuthorizeStart(ctx context.Context, c Caller) Reply
	ConfirmStart(ctx context.Context, c Caller, epoch string) Reply
	RetireEpoch(ctx context.Context, c Caller, epoch string) Reply
}

// CallerChecker is a Handler that checks the caller of each request
// before any of its ops runs, so that a refused caller costs no write.
type CallerChecker interface {
	CheckCaller(c Caller) error
}

// EncodeRequest returns r as one line.
func EncodeRequest(r Request) []byte {
	b, _ := json.Marshal(r)
	return append(b, '\n')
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
	if r.Op != OpAuthorizeStart && r.Op != OpConfirmStart && r.Op != OpRetireEpoch {
		return Request{}, cmp.Or(err, fmt.Errorf("unknown op %.40q", r.Op))
	}
	op := Request{Op: r.Op}
	if err != nil {
		return op, err
	}
	if r.V != 1 {
		return op, fmt.Errorf("unknown v %d", r.V)
	}
	if (r.Op == OpAuthorizeStart) != (r.Epoch == "") {
		return op, fmt.Errorf("%s with epoch %.40q", r.Op, r.Epoch)
	}
	if r.Epoch != "" {
		if _, err := ids.ParseEpochID(r.Epoch); err != nil {
			return op, err
		}
	}
	return r, nil
}

// DecodeReply decodes a line without its LF.
func DecodeReply(b []byte) (Reply, error) {
	var r Reply
	if err := decode(b, &r); err != nil {
		return Reply{}, err
	}
	if r.V != 1 || !slices.Contains(results, r.Result) {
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
// refuses its caller, and BadRequest for anything else. The reply has v 1
// and the request's op, if known.
func answer(ctx context.Context, h Handler, c Caller, b []byte) Reply {
	req, err := DecodeRequest(b)
	var refused error
	if ck, ok := h.(CallerChecker); ok && err == nil {
		refused = ck.CheckCaller(c)
	}
	var r Reply
	switch {
	case err != nil:
		r = Reply{Result: BadRequest, Detail: err.Error()}
	case refused != nil:
		r = Reply{Result: CallerRejected, Detail: refused.Error()}
	case req.Op == OpAuthorizeStart:
		r = h.AuthorizeStart(ctx, c)
	case req.Op == OpConfirmStart:
		r = h.ConfirmStart(ctx, c, req.Epoch)
	default:
		r = h.RetireEpoch(ctx, c, req.Epoch)
	}
	r.V, r.Op = 1, req.Op
	return r
}
