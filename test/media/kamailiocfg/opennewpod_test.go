//go:build g0a && linux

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

package kamailiocfg_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// opened opens Kamailio after a start with the executor's record in dir,
// as Run does, and returns that executor once Kamailio is open.
func (k *g2) opened(dir string, kube executor.Kube, l *lockedAPI) (*executor.Executor, error) {
	k.t.Helper()
	c, err := binrpc.Dial(k.t.Context(), filepath.Join(k.ctl, "kamailio_ctl"))
	if err != nil {
		return nil, err
	}
	k.t.Cleanup(func() { _ = c.Close() })
	waitRTPEngine(k.t, c)
	db := &executor.Postgres{URL: "postgres://kamailio@127.0.0.1:" + k.spec.Env["PGPORT"] + "/kamailio"}
	e, err := executor.Open(dir, c, db, kube)
	if err != nil {
		return nil, err
	}
	k.t.Cleanup(func() { _ = e.Close() })
	// A new record waits for the leader to raise the term from 0.
	_ = e.Fence(k.t.Context())
	l.change(func(a *api) { a.term.Spec.Term = 1 })
	for range 60 {
		if err = errors.Join(e.Fence(k.t.Context()), e.Reopen(k.t.Context())); err == nil {
			break
		}
		time.Sleep(time.Second) //nolint:forbidigo // Run's tick
	}
	return e, err
}

// oneCut returns an API with sets 7 to 11. Kamailio cannot connect to the
// member of set cut.
func oneCut(t *testing.T, cut int32) (executor.Kube, *authorities, *lockedAPI) {
	t.Helper()
	sas := &authorities{}
	_, l := seqAPI(newNGBackend(t, false))
	for id := int32(7); id < 12; id++ {
		sa := l.a.set
		sa.Name, sa.Spec.SetID, sa.Spec.Member = fmt.Sprintf("set-%d", id), id, "udp:"+newNGBackend(t, false).addr
		if id == cut {
			sa.Spec.Member, sa.Spec.Available = "udp:255.255.255.255:2223", false
		}
		*sas = append(*sas, sa)
	}
	kube := l.kube()
	kube.SetAuthorities, kube.RelayEpochs, kube.EndpointOwnerships = sas, registrable(*sas...), owned("127.0.0.1", *sas)
	return kube, sas, l
}

// TestOpenHeldCut opens a Kamailio that started with sets 7 and 8 of five
// in its set database and cannot connect to the member of set 8, so that
// it refuses each reload. One row at most may wait for the next.
func TestOpenHeldCut(t *testing.T) {
	kube, sas, l := oneCut(t, 8)
	var held strings.Builder
	for _, sa := range (*sas)[:2] {
		fmt.Fprintf(&held, "INSERT INTO rtpengine (setid, url) VALUES (%d, '%s');\n", sa.Spec.SetID, sa.Spec.Member)
	}
	k := startSerial(t, kamailio.G2, uaList, held.String())
	_, err := k.opened(t.TempDir(), kube, l)
	n, rows := len(rpcStructs(k.kamcmd("rtpengine.show", "all"))), k.psql("kamailio", "SELECT count(*) FROM rtpengine")
	if err != nil || n != 2 || rows != "3" {
		t.Errorf("Kamailio did not open: %v, with %d sets and %s rows; want sets 7 and 8, and 3 rows", err, n, rows)
	}
}

// TestOpenNewPod opens a Kamailio with an empty set database and five
// SetAuthorities, and then adds set 12. Kamailio cannot connect to the
// member of set 9.
func TestOpenNewPod(t *testing.T) {
	kube, sas, l := oneCut(t, 9)
	k := startSerial(t, kamailio.G2, uaList, "")
	sets := func() int { return len(rpcStructs(k.kamcmd("rtpengine.show", "all"))) }
	start := time.Now()
	e, err := k.opened(t.TempDir(), kube, l)
	n := sets()
	t.Logf("open after %v: %d sets", time.Since(start).Round(100*time.Millisecond), n)
	if err != nil || n != 4 {
		t.Fatalf("Kamailio did not open: %v, with %d sets; want sets 7, 8, 10 and 11", err, n)
	}

	*sas = append(*sas, v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: "set-12"},
		Spec: v1alpha1.SetAuthoritySpec{SetID: 12, Member: "udp:" + newNGBackend(t, false).addr, Revision: 1}})
	// Kamailio refuses a reload within 10 s of the last.
	for range 20 {
		if err = e.Apply(t.Context(), 12); err == nil {
			break
		}
		time.Sleep(time.Second) //nolint:forbidigo // Run's tick
	}
	if n := sets(); err != nil || n != 5 {
		t.Errorf("set 12 not added: %v, %d sets; want 5", err, n)
	}
}
