//go:build linux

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

package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/hostcheck"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/locks"
	"github.com/thc1006/dra-voip/internal/proc"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/sockdiag"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// fakeAPI is one EndpointOwnership on an API server, with every version
// kept for Watch. It answers each new witness request at once, as a
// controller with --witness-source=none does.
type fakeAPI struct {
	mu       sync.Mutex
	eo       v1alpha1.EndpointOwnership // the latest version
	history  []*v1alpha1.EndpointOwnership
	requests int // Gets and status writes
	// onCAS runs when a status write names a txnID, and onRequest when
	// one writes a new witness request. onGet runs once, after the next Get.
	onCAS      func()
	onRequest  func()
	onGet      func()
	listHangs  int // List waits for its ctx to end this many times first
	listErrs   int // List fails this many times next
	lists      int // List calls
	watches    int // Watch calls of every record
	watchErrs  int // a Watch of every record fails this many times first
	watchEnds  int // then this many end at once
	getErrs    int // Get fails this many times first
	statusErrs int // UpdateStatus fails this many times first
	lostCAS    int // this many CASes take effect and fail all the same
	casErrs    int // this many CASes fail without taking effect
	// gone makes Get answer NotFound.
	gone bool
	// hungFor is the ctx timeout of the last List that waited.
	hungFor time.Duration
	// counts are the dialogs each witness shows.
	counts []v1alpha1.WitnessCount
	// watchers get each new version, unless they hold one already.
	watchers []chan *v1alpha1.EndpointOwnership
	// others are more records, which List, Get and UpdateStatus also
	// answer for, by name, with no history.
	others []*v1alpha1.EndpointOwnership
}

// other returns the record of others named name, or nil.
func (a *fakeAPI) other(name string) *v1alpha1.EndpointOwnership {
	if i := slices.IndexFunc(a.others, func(o *v1alpha1.EndpointOwnership) bool { return o.Name == name }); i >= 0 {
		return a.others[i]
	}
	return nil
}

func (a *fakeAPI) Get(ctx context.Context, name string) (*v1alpha1.EndpointOwnership, time.Time, error) {
	locks.NoAPI(ctx)
	a.mu.Lock()
	if a.onGet != nil {
		defer a.onGet()
		a.onGet = nil
	}
	defer a.mu.Unlock()
	a.requests++
	if o := a.other(name); o != nil {
		return o.DeepCopy(), time.Now(), nil
	}
	if a.gone || name != a.eo.Name {
		// The client returns an empty record with NotFound.
		return &v1alpha1.EndpointOwnership{}, time.Time{}, apierrors.NewNotFound(schema.GroupResource{Resource: "endpointownerships"}, name)
	}
	if a.getErrs > 0 {
		a.getErrs--
		return nil, time.Time{}, errors.New("connection refused")
	}
	return a.eo.DeepCopy(), time.Now(), nil
}

func (a *fakeAPI) UpdateStatus(ctx context.Context, eo *v1alpha1.EndpointOwnership, rv string) (*v1alpha1.EndpointOwnership, error) {
	locks.NoAPI(ctx)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.requests++
	if a.statusErrs > 0 {
		a.statusErrs--
		return nil, errors.New("connection refused")
	}
	if o := a.other(eo.Name); o != nil {
		if rv != o.ResourceVersion {
			return nil, apierrors.NewConflict(schema.GroupResource{Resource: "endpointownerships"}, eo.Name, nil)
		}
		o.Status, o.ResourceVersion = *eo.Status.DeepCopy(), rv+"1"
		return o.DeepCopy(), nil
	}
	if rv != a.eo.ResourceVersion {
		return nil, apierrors.NewConflict(schema.GroupResource{Resource: "endpointownerships"}, eo.Name, nil)
	}
	// A rule of the CRD.
	for _, r := range eo.Status.RetiredBlocks {
		if !retires(&a.eo, r.Name) {
			return nil, errors.New("status.retiredBlocks names " + r.Name + ", which the spec does not retire")
		}
	}
	cas := eo.Status.TxnID != a.eo.Status.TxnID
	if cas && a.onCAS != nil {
		a.onCAS()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cas && a.casErrs > 0 {
		a.casErrs--
		return nil, errors.New("connection reset")
	}
	request := eo.Status.WitnessRequest.Nonce != a.eo.Status.WitnessRequest.Nonce
	a.put(eo.Status)
	if cas && a.lostCAS > 0 {
		a.lostCAS--
		return nil, errors.New("timeout")
	}
	out := a.eo.DeepCopy()
	if request && a.onRequest != nil {
		a.onRequest()
	}
	if request {
		st := eo.Status
		st.Witness = v1alpha1.Witness{Nonce: st.WitnessRequest.Nonce, Source: v1alpha1.WitnessSourceNone,
			ReadTime: time.Now().Format(time.RFC3339Nano), Counts: a.counts}
		a.put(st)
	}
	return out, nil
}

// put adds a version with status st.
func (a *fakeAPI) put(st v1alpha1.EndpointOwnershipStatus) {
	a.eo.Status = *st.DeepCopy()
	a.eo.ResourceVersion = strconv.Itoa(len(a.history) + 1)
	a.history = append(a.history, a.eo.DeepCopy())
	for _, w := range a.watchers {
		select {
		case w <- a.eo.DeepCopy():
		default:
		}
	}
}

// Watch of every record, name "", sends the record if it has a name,
// then new versions until ctx ends.
func (a *fakeAPI) Watch(ctx context.Context, name, rv string) (<-chan *v1alpha1.EndpointOwnership, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if name == "" {
		a.watches++
		w := make(chan *v1alpha1.EndpointOwnership, 1)
		switch {
		case a.watchErrs > 0:
			a.watchErrs--
			return nil, errors.New("watch refused")
		case a.watchEnds > 0:
			a.watchEnds--
			close(w)
			return w, nil
		}
		if a.eo.Name != "" {
			w <- a.eo.DeepCopy()
		}
		a.watchers = append(a.watchers, w)
		context.AfterFunc(ctx, func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			a.watchers = slices.DeleteFunc(a.watchers, func(c chan *v1alpha1.EndpointOwnership) bool { return c == w })
			close(w)
		})
		return w, nil
	}
	w := make(chan *v1alpha1.EndpointOwnership, len(a.history))
	after := false
	for _, eo := range a.history {
		if after {
			w <- eo.DeepCopy()
		}
		after = after || eo.ResourceVersion == rv
	}
	return w, nil
}

// testNode is a Node on testDB, with testBlock Available and its events
// in log.
type testNode struct {
	*Node
	log   bytes.Buffer
	epoch time.Time // the record's boottime counts from here
	api   fakeAPI
	res   fakeRelayEpochs
	bqs   fakeBlockQuarantines
	hrs   fakeHolderReleases
	dumps map[sockdiag.Proto]sockdiag.Dump // complete and empty if not set
	kube  *fake.Clientset                  // holds kubeEvents' Events

	// dumpsMu guards dumps, which the periodic scan of a running node reads.
	dumpsMu sync.Mutex
}

func newTestNode(t *testing.T) *testNode {
	t.Helper()
	db := testDB(t)
	addBlock(t, db)
	tn := &testNode{epoch: time.Now()}
	root := t.TempDir()
	n := &Node{NodeName: "worker-a", Record: testRecord, BootID: testUID, Boottime: func() int64 { return 42 }, Monotonic: func() int64 { return 42 },
		Claims: filepath.Join(root, "claims"), Journal: filepath.Join(root, "journal"), CDI: filepath.Join(root, "cdi"),
		RelayUID: os.Getuid(), Namespaces: []string{"voip-demo"}}
	for _, d := range []string{n.Claims, n.Journal, n.CDI} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	n.Events = events.New(&tn.log, testUID, 0, func() (int64, int64) { return int64(time.Since(tn.epoch)), 0 })
	tn.kube = fake.NewClientset()
	n.kubeEvents = publish.NewNodeEvents(tn.kube.CoreV1(), n.NodeName)
	n.Dump = func(_ context.Context, p sockdiag.Proto) (sockdiag.Dump, error) {
		tn.dumpsMu.Lock()
		defer tn.dumpsMu.Unlock()
		if d, ok := tn.dumps[p]; ok {
			return d, nil
		}
		return sockdiag.Dump{Complete: true}, nil
	}
	// Occupied leaves out the sockets not asked for.
	n.DumpPorts = func(ctx context.Context, p sockdiag.Proto, _ netip.Addr, _, _ uint16) (sockdiag.Dump, error) {
		return n.Dump(ctx, p)
	}
	n.Addresses = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("10.77.0.11")}, nil }
	n.PortLimits = func() (endpoint.NodeFacts, error) { return linuxLimits, nil }
	// This process's PID namespace, so that the periodic scan of a running
	// node takes this process's sockets as the relay's.
	ns := selfPIDNS(t)
	n.Caller = func(_, pid int, _ string) (proc.Identity, error) {
		return proc.Identity{PID: pid, StartTicks: 7, BootID: testUID, PIDNamespace: ns}, nil
	}
	n.Alive = func(proc.Identity) (bool, error) { return true, nil }
	n.RelayEpochs = &tn.res
	n.Media = media(0)
	n.SelfCheck = func(context.Context) hostcheck.Report { return hostcheck.Report{NetNSMode: proc.NetNSIoctl} }
	n.BlockQuarantines = &tn.bqs
	n.HolderReleases, n.KubeletCheckpoint = &tn.hrs, filepath.Join(root, "dra_manager_state")
	n.Ledger = &Ledger{DB: db, Record: testRecord, Now: time.Now, GrantFiles: n.grantFiles, StartCheck: n.recheckStart, Stop: func(error) {}}
	const machine = "6a2f41a3-c54c-4ce8-b2d2-0324e1c32e22"
	boot := ids.Nonce{9}
	if err := state.Update(db, func(tx *state.LocalTx) error { return tx.AddBoot(testUID, state.Boot{Nonce: boot}) }); err != nil {
		t.Fatal(err)
	}
	n.Reconcile = reconcile.New(reconcile.Config{Name: testRecord, MachineUUID: machine, Incarnation: 1, BootNonce: boot,
		WitnessSource: v1alpha1.WitnessSourceNone, External: &tn.api, Ledger: n.Ledger, Quarantine: n.quarantine,
		AbandonEnded: n.abandonEnded})
	// The record as this node last wrote it, at generation 0.
	var w ids.WriteID
	if err := n.Ledger.Update(func(tx reconcile.Tx) (err error) { w, err = tx.NextWriteID(); return err }); err != nil {
		t.Fatal(err)
	}
	tn.api.eo = testEO()
	tn.api.eo.Spec.Owners = []v1alpha1.Owner{{MachineUUID: machine, Incarnation: 1}}
	tn.api.put(v1alpha1.EndpointOwnershipStatus{WriterIncarnation: 1, BootNonce: boot.String(), WriteID: w.String()})
	tn.Node = n
	t.Cleanup(n.stopServingAll)
	return tn
}

// captureLog sends the output of slog's default logger and of the log
// package to the returned buffer until the test ends.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	serial(t)
	var b bytes.Buffer
	def, w, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	t.Cleanup(func() {
		slog.SetDefault(def)
		log.SetOutput(w)
		log.SetFlags(flags)
	})
	return &b
}

// setDumps sets dumps while the node may be running.
func (tn *testNode) setDumps(d map[sockdiag.Proto]sockdiag.Dump) {
	tn.dumpsMu.Lock()
	defer tn.dumpsMu.Unlock()
	tn.dumps = d
}

// block reads testBlock.
func (tn *testNode) block(t *testing.T) state.BlockRecord {
	t.Helper()
	var b state.BlockRecord
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		var err error
		b, _, err = tx.Block(testRecord, testBlock)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCommitBlockStateWritesEvent(t *testing.T) {
	tn := newTestNode(t)
	err := tn.commitBlockState(context.Background(), testBlock, func(*ledgerTx, state.BlockRecord) (string, error) {
		return "Cleaning", errors.New("no")
	})
	if err == nil || tn.block(t).State != "Available" || tn.log.Len() != 0 {
		t.Fatalf("failed change: %v, block %s, events %q", err, tn.block(t).State, tn.log.String())
	}
	err = tn.commitBlockState(context.Background(), testBlock, func(*ledgerTx, state.BlockRecord) (string, error) { return "Available", nil })
	if err != nil || tn.log.Len() != 0 {
		t.Fatalf("no move: %v, events %q", err, tn.log.String())
	}
	err = tn.commitBlockState(context.Background(), testBlock, func(*ledgerTx, state.BlockRecord) (string, error) { return "Cleaning", nil })
	if err != nil {
		t.Fatal(err)
	}
	if b := tn.block(t); b.State != "Cleaning" || b.StateBootID != testUID || b.StateBoottime != 42 {
		t.Errorf("block %+v, want Cleaning since boottime 42 of boot %s", b, testUID)
	}
	want := `"kind":"block-state","data":{"block":"` + testBlock + `","from":"Available","to":"Cleaning"}`
	if !strings.Contains(tn.log.String(), want) {
		t.Errorf("events %q, want %s", tn.log.String(), want)
	}
}

func TestGrantFilesFromBlock(t *testing.T) {
	tn := newTestNode(t)
	var got state.GrantFiles
	err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
		if _, err := tn.grantFiles(tx, reconcile.Body{Block: "ep-000000000000000000000000", ClaimUID: testUID}); err == nil {
			t.Error("files of a block that is not there")
		}
		var err error
		got, err = tn.grantFiles(tx, reconcile.Body{Block: testBlock, ClaimUID: testUID})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := files.DecodeEndpointJSON(bytes.TrimSuffix(got.Endpoint, []byte("\n")))
	if err != nil || e.DeviceName != testBlock || e.ClaimUID != testUID {
		t.Errorf("endpoint.json %+v, %v; want block %s of claim %s", e, err, testBlock, testUID)
	}
	if cdi, _, _ := files.CDISpec(testUID); !bytes.Equal(got.CDI, cdi) {
		t.Errorf("CDI spec %q, want %q", got.CDI, cdi)
	}
}

// The claim and block are checked again where the grant intent is written.
func TestGrantFilesRecheck(t *testing.T) {
	for _, c := range []struct {
		state, holder string
		revoke        bool
		want          string
	}{
		{"Available", "", true, ClaimRevoked},
		{"Cooling", "", false, "is Cooling"},
		{"Available", testPod, false, "held by"},
	} {
		tn := newTestNode(t)
		err := state.Update(tn.Ledger.DB, func(tx *state.LocalTx) error {
			if c.revoke {
				if _, err := tx.AddClaim(state.Revoked, testUID, state.ClaimEntry{Source: state.SourceUnprepare}); err != nil {
					return err
				}
			}
			err := tx.ChangeBlock(testRecord, testBlock, func(b *state.BlockRecord) error {
				b.State, b.ClaimUID = c.state, c.holder
				return nil
			})
			if err != nil {
				return err
			}
			if _, err := tn.grantFiles(tx, reconcile.Body{Block: testBlock, ClaimUID: testUID}); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s held by %q, revoked %v: %v, want %q", c.state, c.holder, c.revoke, err, c.want)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCaptureLogRestoresLog(t *testing.T) {
	defer log.SetOutput(log.Writer())
	log.SetOutput(io.Discard)
	flags := log.Flags()
	var b *bytes.Buffer
	t.Run("capture", func(t *testing.T) { b = captureLog(t) })
	log.Print("after the capture")
	if b.Len() != 0 || log.Flags() != flags {
		t.Errorf("after captureLog: buffer %q, log flags %d; want empty, %d", b, log.Flags(), flags)
	}
}
