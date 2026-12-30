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
	"bytes"
	"context"
	"flag"
	"fmt"
	"math/rand/v2"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

var seed = flag.Uint64("seed", 0, "the seed of the sets in TestG2InviteExecutorSets and TestG2Witness; 0 draws one")

// seedBackend is an ngBackend whose address and SDP come from the seed: a
// fake RTPengine on a loopback address other than 127.0.0.1. It answers a
// ping with pong and every other request with the SDP of ip and port, a
// port of a block other than 20000 to 20255, or with an error when it
// fails, and passes each request on to got.
type seedBackend struct {
	addr, ip string
	port     int
	got      chan []byte
}

func newSeedBackend(t *testing.T, r *rand.Rand, fail bool) *seedBackend {
	t.Helper()
	ip := net.IPv4(127, byte(1+r.IntN(254)), byte(r.IntN(256)), byte(1+r.IntN(254)))
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	b := &seedBackend{addr: c.LocalAddr().String(), ip: ip.String(), port: 20256 + 256*r.IntN(170) + r.IntN(256), got: make(chan []byte, 8)}
	sdp := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 %s\r\ns=relay\r\nc=IN IP4 %s\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\n", b.ip, b.ip, b.port)
	reply := fmt.Sprintf("d3:sdp%d:%s6:result2:oke", len(sdp), sdp)
	if fail {
		reply = "d12:error-reason4:test6:result5:errore"
	}
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			cookie, req, _ := bytes.Cut(buf[:n], []byte(" "))
			select {
			case b.got <- bytes.Clone(req):
			default:
			}
			out := reply
			if bytes.Contains(req, []byte("7:command4:ping")) {
				out = "d6:result4:ponge"
			}
			_, _ = c.WriteToUDP([]byte(string(cookie)+" "+out), from)
		}
	}()
	return b
}

// authorities is the SetAuthority API of TestG2InviteExecutorSets and
// TestG2Witness.
type authorities []v1alpha1.SetAuthority

func (l authorities) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	for _, sa := range l {
		if sa.Name == name {
			return sa.DeepCopy(), nil
		}
	}
	return nil, fmt.Errorf("no SetAuthority %s", name)
}

func (l authorities) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	return &v1alpha1.SetAuthorityList{Items: slices.Clone(l)}, nil
}

func (l authorities) UpdateStatus(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	for i := range l {
		if l[i].Name == sa.Name {
			l[i].Status = sa.Status
		}
	}
	return sa, nil
}

// relayEpochs is a RelayEpoch API.
type relayEpochs []v1alpha1.RelayEpoch

func (l relayEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	return &v1alpha1.RelayEpochList{Items: slices.Clone(l)}, nil
}

func (l relayEpochs) UpdateStatus(_ context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	for i := range l {
		if l[i].Name == re.Name {
			l[i].Status = re.Status
		}
	}
	return re, nil
}

// registrable returns a Registrable RelayEpoch of each of sas.
func registrable(sas ...v1alpha1.SetAuthority) relayEpochs {
	var l relayEpochs
	for _, sa := range sas {
		l = append(l, v1alpha1.RelayEpoch{ObjectMeta: metav1.ObjectMeta{Name: sa.Name, CreationTimestamp: metav1.Unix(1, 0)},
			Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: blockOf(sa.Spec.SetID), Incarnation: 1,
				SetID: sa.Spec.SetID, ClaimUID: sa.Spec.ClaimUID, Epoch: sa.Spec.Epoch},
			Status: v1alpha1.RelayEpochStatus{Node: v1alpha1.RelayNodeStatus{Phase: "Registrable"}}})
	}
	return l
}

// blockOf is the name of the block of set id.
func blockOf(id int32) string { return fmt.Sprintf("ep-%d", id) }

// owned is the record of the blocks of sas on ip, which worker-a owns.
func owned(ip string, sas authorities) records {
	eo := v1alpha1.EndpointOwnership{ObjectMeta: metav1.ObjectMeta{Name: "eo-a"}, Spec: v1alpha1.EndpointOwnershipSpec{
		LocalIP: ip, Owners: []v1alpha1.Owner{{NodeName: "worker-a", Incarnation: 1}}}}
	for _, sa := range sas {
		eo.Spec.Blocks = append(eo.Spec.Blocks, v1alpha1.BlockEntry{Name: blockOf(sa.Spec.SetID), KamailioSetID: sa.Spec.SetID})
	}
	return records{eo}
}

// drawSet returns a SetAuthority of set id whose member is addr, a
// candidate with its revision, Claim UID and epoch drawn from r.
// Revisions are above 1, so that a key with revision and candidate swapped
// reads as no candidate.
func drawSet(r *rand.Rand, id int32, addr string) v1alpha1.SetAuthority {
	return v1alpha1.SetAuthority{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SetAuthorityName(id)}, Spec: v1alpha1.SetAuthoritySpec{
		SetID: id, Member: "udp:" + addr, Revision: 2 + r.Int64N(1000), Term: 1, Registered: true, Available: true, Candidate: true,
		ClaimUID: fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", r.Uint32(), r.IntN(1<<16), r.IntN(1<<16), r.IntN(1<<16), r.Uint64N(1<<48)),
		Epoch:    fmt.Sprintf("%016x%016x", r.Uint64(), r.Uint64())}}
}

// TestG2InviteExecutorSets routes a call through the keys the executor
// writes, which the other route tests write by hand, with set IDs,
// addresses, Claim UIDs and epochs drawn from the seed. The executor opens
// the two lowest sets, and the first one's relay refuses offers, so a call
// that tries it first connects through the second; the third set is in the
// set database only.
func TestG2InviteExecutorSets(t *testing.T) {
	s := *seed
	if s == 0 {
		s = rand.Uint64N(1 << 53)
	}
	t.Logf("seed %d", s)
	r := rand.New(rand.NewPCG(s, 0))
	var ids []int32
	for len(ids) < 3 {
		if id := 2 + r.Int32N(1<<20); !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	backends := []*seedBackend{newSeedBackend(t, r, true), newSeedBackend(t, r, false), newSeedBackend(t, r, false)}
	// The rows are there before Kamailio starts: rtpengine refuses a
	// reload seconds after its start, so the executor writes none.
	var rows string
	var sas authorities
	for i, b := range backends {
		rows += fmt.Sprintf("INSERT INTO rtpengine (setid, url) VALUES (%d, 'udp:%s');\n", ids[i], b.addr)
		t.Logf("set %d: relay %s, SDP port %d", ids[i], b.addr, b.port)
		// The third set is in the set database only.
		if i == 2 {
			break
		}
		sas = append(sas, drawSet(r, ids[i], b.addr))
		t.Logf("set %d: Claim UID %s, epoch %s", ids[i], sas[i].Spec.ClaimUID, sas[i].Spec.Epoch)
	}
	k := startG2(t, rows)
	k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: registrable(sas...), EndpointOwnerships: owned("127.0.0.1", sas), Warn: event, Note: event})

	for _, sa := range sas {
		if sa.Status.ReadBack != "Matched" {
			t.Errorf("set %d: read back %q, want Matched", sa.Spec.SetID, sa.Status.ReadBack)
		}
	}

	callee, _ := newCallee(t, "", 200)
	// The Call-ID picks the first set to try; find one that tries the
	// lower set first, so that both sets must be on the list.
	var call string
	var m sipmsg.Message
	var tried, connected [][]byte
	for i := 0; len(tried) == 0 && i < 20; i++ {
		call = fmt.Sprintf("executor-sets-%d", i)
		if _, m = k.invite(call, "callee@"+callee); m.Status != 200 {
			t.Fatalf("INVITE %s: final response %d, want the callee's 200", call, m.Status)
		}
		tried, connected = offers(backends[0].got), offers(backends[1].got)
	}
	if len(tried) == 0 {
		t.Fatalf("no Call-ID tried set %d first", ids[0])
	}
	for i, got := range [][][]byte{tried, connected} {
		want := sas[i].Spec
		if len(got) != 1 {
			t.Errorf("%s: set %d got %d offers, want 1", call, want.SetID, len(got))
			continue
		}
		for _, f := range []string{fmt.Sprintf("13:dra-claim-uid%d:%s", len(want.ClaimUID), want.ClaimUID),
			fmt.Sprintf("15:dra-relay-epoch%d:%s", len(want.Epoch), want.Epoch)} {
			if !bytes.Contains(got[0], []byte(f)) {
				t.Errorf("%s: the offer to set %d has no %s:\n%s", call, want.SetID, f, got[0])
			}
		}
	}
	chosen, want := backends[1], sas[1].Spec
	if sdp := string(m.Body); !strings.Contains(sdp, "c=IN IP4 "+chosen.ip+"\r\n") || !strings.Contains(sdp, fmt.Sprintf("m=audio %d ", chosen.port)) {
		t.Errorf("%s: the caller got the SDP\n%s\nwant the one of set %d's relay, %s port %d", call, sdp, want.SetID, chosen.ip, chosen.port)
	}
	dra := fmt.Sprintf("dra: %d:%s:%s:", want.SetID, want.ClaimUID, want.Epoch)
	if list := k.kamcmd("dlg.list"); !bytes.Contains(list, []byte(dra)) {
		t.Errorf("dlg.list has no %q:\n%s", dra, list)
	}
	if got := offers(backends[2].got); len(got) != 0 {
		t.Errorf("set %d, which the executor did not open, got %d offers, want none:\n%s", ids[2], len(got), got[0])
	}
}

// executor opens an executor on k's ctl socket and set database that uses
// the API through kube, with a ControlTerm of its own, and opens Kamailio
// once the term is raised to 1.
func (k *g2) executor(kube executor.Kube) *executor.Executor {
	k.t.Helper()
	a := &api{term: v1alpha1.ControlTerm{ObjectMeta: metav1.ObjectMeta{Name: "kamailio-0"}}}
	kube.Term, kube.ControlTerms = a.term.Name, terms{a}
	port, err := k.rt.ExecOutput(k.t.Context(), k.db, "printenv", "PGPORT")
	if err != nil {
		k.t.Fatal(err)
	}
	db := &executor.Postgres{URL: "postgres://kamailio@127.0.0.1:" + strings.TrimSpace(string(port)) + "/kamailio"}
	c, err := binrpc.Dial(k.t.Context(), filepath.Join(k.ctl, "kamailio_ctl"))
	if err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(func() { _ = c.Close() })
	e, err := executor.Open(k.t.TempDir(), c, db, kube)
	if err != nil {
		k.t.Fatal(err)
	}
	k.t.Cleanup(func() { _ = e.Close() })
	// A new record waits for the leader to raise the term from 0.
	if err := e.Fence(k.t.Context()); err == nil {
		k.t.Fatal("Fence at term 0: no error, want a refusal until the term is raised")
	}
	a.term.Spec.Term = 1
	if err := e.Fence(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
	waitRTPEngine(k.t, c)
	if err := e.Reopen(k.t.Context()); err != nil {
		k.t.Fatal(err)
	}
	return e
}

// offers returns the offers among the requests c holds now.
func offers(c chan []byte) [][]byte {
	var o [][]byte
	for len(c) > 0 {
		if req := <-c; bytes.Contains(req, []byte("7:command5:offer")) {
			o = append(o, req)
		}
	}
	return o
}
