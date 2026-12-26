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

package executor

import (
	"errors"
	"fmt"
	"net"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TestSilentPostgres reconciles sets that Kamailio lacks with a PostgreSQL
// that takes connections and answers nothing: each tick fences the term
// or, once the term is below the committed one, closes Kamailio, which is
// not reloaded.
func TestSilentPostgres(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	e, ctl, api := applier(t)
	e.db = &Postgres{URL: "postgres://kamailio@" + l.Addr().String() + "/kamailio"}
	ctl.nodes = nil
	for id := int32(8); id < 12; id++ {
		name := fmt.Sprintf("set-%d", id)
		api.sets[name] = &v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: v1alpha1.SetAuthoritySpec{SetID: id, Member: fmt.Sprintf("udp:10.0.0.%d:2223", id), Revision: 1}}
	}
	for term := int64(4); term < 7; term++ {
		api.term.Spec.Term = term
		start := time.Now()
		err := e.reconcile(t.Context())
		if d := time.Since(start); err == nil || d > postgresWait+2*time.Second || api.term.Status.FenceAck.Term != term {
			t.Errorf("term %d: %v after %v, fenceAck %+v; want an error in %v and the term fenced",
				term, err, d, api.term.Status.FenceAck, postgresWait)
		}
	}
	// The set database is not asked again so soon.
	ctl.shv["auth_ready"], api.term.Spec.Term = 1, 1
	start := time.Now()
	if err := e.reconcile(t.Context()); time.Since(start) > time.Second || ctl.shv["auth_ready"] != 0 {
		t.Errorf("term 1: %v after %v, auth_ready %d; want Kamailio closed at once", err, time.Since(start), ctl.shv["auth_ready"])
	}
	if slices.Contains(ctl.writes(), "rtpengine.reload") {
		t.Errorf("writes %q, want no reload", ctl.writes())
	}
}

// TestPostgresAskedAgain checks that a call within postgresWait of one
// that got no answer fails with its error, and that a later one tries to
// connect.
func TestPostgresAskedAgain(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close() // refuses connections
	silent := errors.New("no answer")
	for ago, want := range map[time.Duration]bool{0: true, postgresWait: false} {
		p := &Postgres{URL: "postgres://kamailio@" + l.Addr().String() + "/kamailio", noAnswer: silent, at: time.Now().Add(-ago)}
		if _, err := p.Rows(t.Context()); err == nil || errors.Is(err, silent) != want {
			t.Errorf("%v after a call without an answer: %v, want its error again: %t", ago, err, want)
		}
	}
}
