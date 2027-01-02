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
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bolt "go.etcd.io/bbolt"
	"golang.org/x/net/netutil"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/dynamic-resource-allocation/kubeletplugin"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/internal/publish"
	"github.com/thc1006/dra-voip/internal/reconcile"
	"github.com/thc1006/dra-voip/internal/state"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// period is reconcile.Period, shorter in tests.
var period = reconcile.Period

// closeLock is (*state.Lock).Close; a seam for tests.
var closeLock = (*state.Lock).Close

// readyzTimeout bounds each read, write and idle wait of a /readyz
// connection; readyzConns connections are served at once.
const (
	readyzTimeout = 2 * time.Second
	readyzConns   = 8
)

// Store is the API server's EndpointOwnerships: External outside tests.
type Store interface {
	reconcile.ExternalStore
	List(ctx context.Context) ([]v1alpha1.EndpointOwnership, error)
}

// Config is what Run needs besides the Node's host probes and directories.
type Config struct {
	StateDir      string // holds the lock file and state.db
	RunDir        string // holds the generation mirrors, on tmpfs
	Socket        string // the single-instance abstract socket
	MachineUUID   string // the host's product_uuid
	WitnessSource string
	Store         Store
	Kube          kubernetes.Interface
	KubeConfig    *rest.Config // makes the client that watches the ResourceSlices, Kube does if nil
	// The kubelet's directories for the plugin's socket and its registration.
	PluginDir, RegistrarDir string
	// Listen binds /readyz once Run holds the lock; Run closes it.
	Listen func() (net.Listener, error)
	// Handover, if set, has Run wait for a held lock and yield its own. /readyz
	// names its Pod then.
	Handover *Handover
}

// Run is dra-voip-node: it takes the node's locks, opens state.db once it
// is verified, or archived when corrupt, makes the claims and journal
// directories, reconciles the record the node owns, rebuilds its claims'
// files and archives those of claims state.db does not know, then
// registers with the kubelet, adds the blocks the record gains and
// publishes the record's blocks each round, every reconcile.Period, until
// ctx ends; once the record is served, reconcile.Periodic runs the rounds,
// and more while a block is Cleaning and when Cooling ends.
// n carries the host probes and the directories; Run sets its record. A
// row of the reconcile table the node does not handle ends Run with a
// RowError, and a commit whose outcome is unknown with its
// *state.CommitError, once the marker of the commit is written. A corrupt
// value in state.db ends it with a CorruptError. Its last
// event is a stop event, with the error Run returns. Its first state.db
// write migrates the database to this binary's schema.
func Run(ctx context.Context, n *Node, cfg Config) (err error) {
	// The first deferred call runs last, after every other event.
	defer func() {
		stop := map[string]string{}
		if err != nil {
			stop["error"] = err.Error()
		}
		_ = n.Events.Record("stop", stop)
	}()
	marker := runFile(cfg.RunDir, state.CommitErrorPath)
	// The next start in this boot settles the commit (design L403).
	note := func(ce *state.CommitError) {
		if err := state.NoteCommitError(marker, n.BootID, ce, time.Now()); err != nil {
			slog.Error("commit error marker not written", "err", err)
		}
	}
	n.kubeEvents = publish.NewNodeEvents(cfg.Kube.CoreV1(), n.NodeName)
	n.cleaning = make(chan struct{}, 1)
	// It needs no state, so a new release that fails it keeps the old one
	// running during a rolling update.
	if err := n.selfCheck(ctx); err != nil {
		return err
	}
	acquire := func(path string) (*state.Lock, error) { return state.AcquireLock(cfg.Socket, path) }
	var ho *handover
	// The time of a Pod that asked for the lock runs while it checks state.db.
	octx, stopOpen := context.WithCancel(ctx)
	defer stopOpen()
	if cfg.Handover != nil {
		if ho, err = openHandover(*cfg.Handover); err != nil {
			return err
		}
		take := acquire
		acquire = func(path string) (*state.Lock, error) {
			l, err := ho.lock(ctx, func() (*state.Lock, error) { return take(path) })
			if ho.since = time.Now(); ho.asked {
				time.AfterFunc(ho.ready, stopOpen)
			}
			return l, err
		}
	}
	lock, db, v, err := openState(octx, cfg.StateDir, cfg.RunDir, acquire, cfg.MachineUUID, n.BootID)
	if errors.Is(err, errStoppedWaiting) {
		return nil
	}
	if err != nil && octx.Err() != nil && ctx.Err() == nil {
		// A check that was cut off refuses nothing.
		if re, ok := errors.AsType[*state.RefusalError](err); ok && re.Report.Verdict == state.Incomplete {
			err = fmt.Errorf("the check of %s did not end: %s", re.Path, re.Report.Evidence)
		}
		err = fmt.Errorf("%w: %w", errNotReady, err)
	}
	n.reportVerified(ctx, v, err)
	// The commit of a new state.db.
	if ce, ok := errors.AsType[*state.CommitError](err); ok && ce.Unknown {
		note(ce)
	}
	if err != nil {
		return err
	}
	// The next node opens state.db only once it holds the lock.
	defer func() {
		_ = db.Close()
		_ = n.Events.Record("unlock", map[string]string{"socket": cfg.Socket})
		_ = closeLock(lock)
	}()
	_ = n.Events.Record("lock", map[string]string{"socket": cfg.Socket})
	readyz, err := cfg.Listen()
	if err != nil {
		return err
	}
	// Also on the returns before srv.Serve takes it.
	defer func() { _ = readyz.Close() }()
	n.lostCommit = v.lostCommit
	// Of an earlier process in this boot.
	n.unstored, err = state.Unstored(runFile(cfg.RunDir, state.UnstoredPath), n.BootID)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	var stopErr atomic.Pointer[error] // what the ledger stopped on
	var handed atomic.Pointer[error]  // why the handover ended Run
	defer func() {
		cancel()
		err = endedBy(handed.Load(), err)
		stopped := stopErr.Load()
		if stopped == nil {
			return
		}
		err = *stopped
		if ve, ok := errors.AsType[*state.ValueError](err); ok {
			err = &CorruptError{db.Path(), ve}
			n.kubeEvents.Send(context.WithoutCancel(ctx), corev1.EventTypeWarning, "StateCorrupt", db.Path(), err.Error())
		}
	}()
	stop := func(err error) {
		if ce, ok := errors.AsType[*state.CommitError](err); ok {
			note(ce)
		}
		stopErr.Store(&err)
		cancel()
	}
	// Root's and 0700, like the state directory.
	for _, d := range []string{n.Claims, n.Journal} {
		if err := files.MakeDir(d, 0o700); err != nil {
			return fmt.Errorf("state directory: %w", err)
		}
	}
	d := Driver{events: n.kubeEvents}
	// The node registers once a round found no record of its own or
	// rebuilt the held claims' files of its record (design L227).
	var concluded atomic.Bool
	// The StateArchived Event goes out once a start.
	reported := false
	found := false   // a round found the node's record
	refused := false // the records of other machines were refused this start
	err = state.Migrate(db, n.Boottime())
	var nonce ids.Nonce
	if err == nil {
		nonce, err = bootNonce(db, n.BootID)
	}
	if ce, ok := errors.AsType[*state.CommitError](err); ok && ce.Unknown {
		stop(ce)
	}
	if err != nil {
		return err
	}
	// One ledger for the run, so that a stop, a freeze or a mirror behind
	// state.db outlasts a start attempt that fails.
	var ledger *Ledger
	var helper *kubeletplugin.Helper
	attempt := 0 // the Publisher starts one plugin at a time
	var pb publication
	// Only the DRA build grants through the kubelet plugin.
	dra := endpoint.BuildAuthority == endpoint.AuthorityDRA
	if dra {
		pb.p = publish.NewPublisher(ctx, n.NodeName, n.Events, func(ctx context.Context, uid types.UID) (publish.Plugin, error) {
			attempt++
			_ = n.Events.Record("register", map[string]any{"node": n.NodeName, "attempt": attempt})
			h, err := kubeletplugin.Start(ctx, &d, kubeletplugin.DriverName(endpoint.DriverName),
				kubeletplugin.NodeName(n.NodeName), kubeletplugin.NodeUID(uid), kubeletplugin.KubeClient(cfg.Kube),
				kubeletplugin.HealthService(false), kubeletplugin.PluginDataDirectoryPath(cfg.PluginDir),
				kubeletplugin.RegistrarDirectoryPath(cfg.RegistrarDir))
			helper = h
			result := map[string]any{"attempt": attempt}
			if err != nil {
				result["error"] = err.Error()
			}
			_ = n.Events.Record("register-result", result)
			return h, err
		})
		if cfg.KubeConfig != nil {
			if err := pb.p.WatchClient(cfg.KubeConfig); err != nil {
				return err
			}
		}
		n.publishTainted = func(ctx context.Context, block string) error { return pb.prepared(ctx, n, block) }
		n.publishTaints = func(ctx context.Context) error { return pb.taint(ctx, n) }
	}
	// Before state.db closes, no kubelet call or socket request is left
	// to write to it.
	defer func() {
		cancel()
		pb.starts.Wait()
		if helper != nil {
			helper.Stop()
			_ = n.Events.Record("unregistered", map[string]any{"attempt": attempt})
		}
		d.calls.Wait()
		n.stopServingAll()
	}()
	// setUp sets n up for record eo with ledger l, or with a new one if l
	// is another record's, and returns the ledger.
	setUp := func(eo *v1alpha1.EndpointOwnership, l *Ledger) *Ledger {
		if l == nil || l.Record != eo.Name {
			l = &Ledger{DB: db, Record: eo.Name, Now: time.Now, GrantFiles: n.grantFiles, StartCheck: n.recheckStart,
				Mirror: cfg.RunDir, Stop: stop}
		}
		n.Record, n.Ledger = eo.Name, l
		n.Reconcile = reconcile.New(reconcile.Config{Name: eo.Name, MachineUUID: cfg.MachineUUID,
			Incarnation: eo.Spec.Owners[len(eo.Spec.Owners)-1].Incarnation, BootNonce: nonce,
			WitnessSource: cfg.WitnessSource, External: cfg.Store, Ledger: n.Ledger, Events: n.Events,
			Quarantine: n.quarantine, AbandonEnded: n.abandonEnded})
		return l
	}
	adopt := func(ctx context.Context) error {
		if d.node.Load() != nil {
			return nil
		}
		// An API server not reached yet, as right after a boot, would
		// hold the round for the client's 30 s dial timeout.
		lctx, cancel := context.WithTimeout(ctx, 2*reconcile.TAPI)
		all, err := cfg.Store.List(lctx)
		cancel()
		if err != nil {
			return fmt.Errorf("%w: list records: %w", reconcile.ErrRetry, err)
		}
		eo, err := owned(all, n.NodeName)
		var others []*v1alpha1.EndpointOwnership
		if err == nil {
			others, err = ownedElsewhere(db, all, n.NodeName, cfg.MachineUUID)
		}
		if err == nil && !reported {
			err = n.reportArchive(ctx, db, eo)
			reported = err == nil
		}
		if err == nil && eo == nil {
			n.reportGone(ctx, db, all, cfg.MachineUUID)
		}
		if eo == nil && len(others) == 0 || err != nil {
			if err == nil {
				concluded.Store(true)
			}
			return err
		}
		// A record acked here whose last owner is another machine on
		// another node is refused, as row 3, before the node's own record
		// is served. Without a record of its own, the node stops with the
		// row error.
		if !refused || eo == nil {
			var errs []error
			for _, o := range others {
				setUp(o, nil)
				err := n.reconcileStart(ctx, o)
				switch {
				case eo == nil:
					errs = append(errs, err)
				case !onlyRow3(err):
					// Tried again before the node's own record is served. %v
					// keeps the row error from ending Run.
					n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "RecordNotRefused", o.Name, fmt.Sprintf(
						"the node serves no record of its own until the steps that isolate record %s of another machine succeed: %v", o.Name, err))
					return fmt.Errorf("%w: record %s not refused: %v", reconcile.ErrRetry, o.Name, err)
				}
			}
			if err := errors.Join(errs...); err != nil || eo == nil {
				if err == nil {
					concluded.Store(true)
				}
				return err
			}
			refused = true
		}
		found, ledger = true, setUp(eo, ledger)
		if err := n.reconcileStart(ctx, eo); err != nil {
			return err
		}
		// D11-G1's counterexample registers before the rebuild.
		err = fault.Point(fault.StartRegisterEarly)
		if errors.Is(err, fault.ErrReorder) {
			err = pb.publish(ctx, cfg.Kube, nil, n.NodeName)
		}
		if err != nil {
			return err
		}
		if err := n.rebuild(ctx); err != nil {
			return err
		}
		arch, err := n.archiveOrphans(ctx, cfg.StateDir)
		if arch != "" {
			_ = n.Events.Record("orphans-archived", map[string]string{"archive": arch})
		}
		if err != nil {
			return err
		}
		if err := n.rewatch(ctx); err != nil {
			return err
		}
		d.node.Store(n)
		concluded.Store(true)
		return nil
	}
	unready := func() string { return notStarted(ctx, &concluded) }
	if dra {
		unready = func() string {
			if why := pb.p.Unready(); why != "" || !n.unread.Load() {
				return why
			}
			return "an AddressPartition or the port sysctls not read yet"
		}
	}
	if ho != nil {
		var handing sync.WaitGroup
		handing.Go(func() {
			if err := ho.serve(ctx, func(pod string) {
				_ = n.Events.Record("yield", map[string]string{"pod": pod})
				handed.Store(&ErrYielded)
				cancel()
			}); err != nil {
				slog.Warn("no handover requests are taken", "err", err)
			}
		})
		handing.Go(func() {
			ho.watch(ctx, unready, func(err error) {
				handed.Store(&err)
				cancel()
			})
		})
		defer func() {
			cancel()
			handing.Wait()
		}()
	}
	if err := adopt(ctx); err != nil {
		if !errors.Is(err, reconcile.ErrRetry) {
			return err
		}
		slog.Warn("first round failed", "err", err)
	}
	var watching sync.WaitGroup
	if dra {
		watching.Go(func() { pb.p.Watch(ctx, cfg.Kube, d.events) })
	}
	defer func() {
		cancel() // Watch may wait for a publication, which ends with ctx
		watching.Wait()
	}()
	// Until a round finds this node's record, a watch wakes the next
	// round when the record is made.
	wake := make(chan struct{}, 1)
	actx, stopWake := context.WithCancel(ctx)
	defer stopWake()
	if !found {
		watching.Go(func() { watchOwned(actx, cfg.Store, n.NodeName, wake) })
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if ho != nil {
			w.Header().Set(publish.PodHeader, ho.PodUID)
		}
		if why := unready(); why != "" {
			http.Error(w, why, http.StatusServiceUnavailable)
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: readyzTimeout, ReadTimeout: readyzTimeout,
		WriteTimeout: readyzTimeout, IdleTimeout: readyzTimeout, MaxHeaderBytes: 4 << 10}
	go func() { _ = srv.Serve(netutil.LimitListener(readyz, readyzConns)) }()
	defer func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	var boot, mono int64 // when the last round began
	// The work of a round once the record is served. Only the write-back
	// decides whether Periodic writes a heartbeat after it.
	// SyncEpochStatus comes before FinishCooling.
	round := func(ctx context.Context) error {
		boot, mono = n.Boottime(), n.Monotonic()
		n.kubeEvents.Resend(ctx)
		err := errors.Join(n.reconcileRound(ctx), n.WatchEpochs(ctx), n.RetryQuarantines(ctx), n.Clean(ctx), n.ScanSockets(ctx), n.SyncBlockQuarantines(ctx),
			n.SyncRelayEpochs(ctx), n.SyncEpochStatus(ctx), n.FinishCooling(ctx), n.CollectEpochs(ctx), n.reportPodsGone(ctx, cfg.Kube),
			n.RetireBlocks(ctx), n.AddBlocks(ctx), n.AnswerHolderReleases(ctx, cfg.Kube), pb.publish(ctx, cfg.Kube, n, n.NodeName), n.countBlocks(),
			n.reportAccess(ctx))
		if err != nil {
			slog.Warn("periodic round failed", "err", err)
		}
		return n.writeBack(ctx)
	}
	// Before its record is served there is no Reconciler to run
	// reconcile.Periodic.
	t := time.NewTicker(period)
	defer t.Stop()
	for {
		err := adopt(ctx)
		if row, ok := errors.AsType[*RowError](err); ok {
			return row
		}
		switch {
		case d.node.Load() != nil:
			err = errors.Join(err, n.Reconcile.SyncTightenings(ctx), round(ctx))
		case concluded.Load():
			n.kubeEvents.Resend(ctx)
			err = errors.Join(err, pb.publish(ctx, cfg.Kube, nil, n.NodeName))
		}
		if err != nil {
			slog.Warn("periodic round failed", "err", err)
		}
		// Once found, the record's own writes must not wake the retries,
		// nor a wake sent before the watch ended.
		w := wake
		if found {
			stopWake()
			w = nil
		}
		if d.node.Load() != nil {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-w:
		}
	}
	stopped, err := n.watchGrants(ctx, cfg.Kube)
	if err != nil {
		return err
	}
	// What it does for a claim or a Pod writes to state.db.
	defer stopped()
	// Periodic ends only when ctx does.
	_ = n.Reconcile.Periodic(ctx, period, round, func() (time.Duration, bool) { return n.nextWait(boot, mono) }, n.cleaning)
	return nil
}

// notStarted is the reason /readyz gives in a build without a publisher:
// "" once a round found no record of the node's own or served its record,
// until ctx ends.
func notStarted(ctx context.Context, concluded *atomic.Bool) string {
	switch {
	case ctx.Err() != nil:
		return "node stopped"
	case !concluded.Load():
		return "no round concluded yet"
	}
	return ""
}

// selfCheck runs n.SelfCheck and records its outcome; a failed check
// stops the start before the node registers (design L209).
func (n *Node) selfCheck(ctx context.Context) error {
	r := n.SelfCheck(ctx)
	var failed []string
	for _, c := range r.Checks {
		if !c.OK {
			failed = append(failed, c.Name+": "+c.Detail)
		}
	}
	slog.Info("self check", "netnsMode", r.NetNSMode, "warnings", r.Warnings, "failed", failed)
	_ = n.Events.Record("self-check", map[string]any{"netnsMode": r.NetNSMode.String(), "warnings": r.Warnings, "failed": failed})
	if len(failed) > 0 {
		return fmt.Errorf("self check failed: %s", strings.Join(failed, "; "))
	}
	return nil
}

// reportArchive logs and sends the Warning Event StateArchived while
// state.db is the new database of a corruption path and the record of eo,
// if any, has acked no generation in it (design L403), so that a start
// that stopped after the archive sends it again.
func (n *Node) reportArchive(ctx context.Context, db *bolt.DB, eo *v1alpha1.EndpointOwnership) error {
	record := ""
	if eo != nil {
		record = eo.Name
	}
	var mk state.Marker
	var ok bool
	if err := state.View(db, func(tx *state.LocalTx) (err error) { mk, ok, err = newArchive(tx, record); return err }); err != nil {
		return err
	}
	if !ok {
		return nil
	}
	arch := filepath.Dir(mk.Path)
	slog.Warn("the corrupt state database is archived", "archive", arch, "sha256", mk.SHA256, "reason", mk.Reason)
	_ = n.Events.Record("state-archived", map[string]string{"archive": arch, "reason": mk.Reason})
	n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "StateArchived", arch,
		fmt.Sprintf("the corrupt %s is archived in %s (%s); a new one is in its place", state.DBName, arch, mk.Reason))
	return nil
}

// publication publishes the blocks of a record when they or the Node's
// UID change, or when its Publisher asks again: each publication is a
// new generation of the pool. mu guards the fields below it.
type publication struct {
	p       *publish.Publisher
	mu      sync.Mutex
	done    bool
	uid     types.UID
	entries []publish.Entry
	addrs   []netip.Addr // the host's addresses as last read
	read    bool         // addrs were read once
	running bool         // a start still runs
	started chan error   // gets the result of the last start
	starts  sync.WaitGroup
}

// publish publishes the blocks of n, if any, for the Node node. A block
// whose localIP is on no interface gets a LocalIPAbsent Event instead, and
// a block of another authority that is not Retired a BlockOtherAuthority
// Event.
// When the host's addresses cannot be read, the last ones read apply,
// or none before the first read: a failed read must not hold back taints.
// Without a Publisher, as in the baseline build, it publishes nothing.
func (pb *publication) publish(ctx context.Context, kube kubernetes.Interface, n *Node, node string) error {
	if pb.p == nil {
		return nil
	}
	gctx, cancel := context.WithTimeout(ctx, reconcile.TAPI)
	nd, err := kube.CoreV1().Nodes().Get(gctx, node, metav1.GetOptions{})
	cancel()
	if err != nil {
		return err
	}
	if n == nil {
		if err := pb.start(ctx, nil, nd.UID); err != nil {
			return err
		}
		// No Prepare comes in before the record is served.
		pb.mu.Lock()
		defer pb.mu.Unlock()
		return pb.send(ctx, nd.UID, nil)
	}
	addrs, err := n.Addresses()
	pb.mu.Lock()
	if err != nil {
		slog.Warn("host addresses not read; the last ones read apply", "err", err)
	} else {
		pb.addrs, pb.read = addrs, true
	}
	pb.mu.Unlock()
	if err := pb.start(ctx, n, nd.UID); err != nil {
		return err
	}
	pb.mu.Lock()
	absent, other, err := pb.update(ctx, n, nd.UID)
	pb.mu.Unlock()
	for _, e := range absent {
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, "LocalIPAbsent", e.Name,
			fmt.Sprintf("block %s is not published: its localIP %v is on no interface of the node", e.Name, e.Block.LocalIP))
	}
	for _, e := range other {
		n.kubeEvents.Send(ctx, corev1.EventTypeWarning, BlockOtherAuthority, e.Name,
			fmt.Sprintf("block %s is not published: it is granted by %s, not %s", e.Name, e.Block.Authority, endpoint.BuildAuthority))
	}
	return err
}

// start publishes the blocks of n, if any, for the Node with uid through a
// new plugin, unless one publishes them for uid. The plugin's first
// publication waits for its slice informer to sync, so it runs without
// pb.mu or the local lock, with done false. After TAPI start leaves it
// running, and the next start waits for the same one, or for its end when
// uid is another. Once it succeeds, update publishes what n's blocks
// changed since, whether a round waits or not.
func (pb *publication) start(ctx context.Context, n *Node, uid types.UID) error {
	pb.mu.Lock()
	if pb.done && pb.uid == uid {
		pb.mu.Unlock()
		return nil
	}
	if !pb.running {
		select {
		case err := <-pb.started:
			// It ended after its round gave up.
			if err != nil {
				slog.Warn("first publication failed, trying again", "err", err)
			}
		default:
		}
		pb.done = false
		var entries []publish.Entry
		if n != nil {
			err := n.Ledger.update(ctx, func(tx *ledgerTx) (err error) { entries, _, _, err = n.entries(tx, pb.onHost); return err })
			if err != nil {
				pb.mu.Unlock()
				return err
			}
		}
		started := make(chan error, 1)
		pb.started, pb.running = started, true
		pb.starts.Go(func() {
			err := pb.p.Publish(ctx, uid, entries)
			pb.mu.Lock()
			defer pb.mu.Unlock()
			if err == nil {
				pb.done, pb.uid, pb.entries = true, uid, entries
				if n != nil {
					// The blocks may have changed while it waited.
					if _, _, err := pb.update(ctx, n, uid); err != nil {
						slog.Warn("blocks not published after the first publication, trying again", "err", err)
					}
				}
			}
			pb.running = false
			started <- err
		})
	}
	started := pb.started
	pb.mu.Unlock()
	select {
	case err := <-started:
		pb.mu.Lock()
		defer pb.mu.Unlock()
		if err == nil && pb.uid != uid {
			err = fmt.Errorf("%w: the first publication was for another UID of the Node", reconcile.ErrRetry)
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(reconcile.TAPI):
		return fmt.Errorf("%w: the first publication waits for the ResourceSlices", reconcile.ErrRetry)
	}
}

// update publishes n's blocks for the Node with uid under the local
// lock, so that no commit falls between the read and the publication
// (design L99), and returns those left out as absent and as other, as
// entries does. pb.mu is held.
func (pb *publication) update(ctx context.Context, n *Node, uid types.UID) (absent, other []publish.Entry, err error) {
	err = n.Ledger.update(ctx, func(tx *ledgerTx) error {
		entries, a, o, err := n.entries(tx, pb.onHost)
		if err != nil {
			return err
		}
		absent, other = a, o
		return pb.send(ctx, uid, entries)
	})
	return absent, other, err
}

// prepared publishes n's blocks for the Node's UID as last read, then
// waits until the API shows block with the taint of its state. It fails
// while no plugin publishes the blocks or block is left out.
func (pb *publication) prepared(ctx context.Context, n *Node, block string) error {
	pb.mu.Lock()
	if !pb.done {
		pb.mu.Unlock()
		return errors.New("no plugin publishes the blocks")
	}
	_, _, err := pb.update(ctx, n, pb.uid)
	state := ""
	for _, e := range pb.entries {
		if e.Name == block {
			state = e.State
		}
	}
	pb.mu.Unlock()
	switch {
	case err != nil:
		return err
	case state == "":
		return fmt.Errorf("block %s is not published", block)
	}
	return pb.p.WaitTaint(ctx, block, state)
}

// taint publishes the last publication again, each block that is not
// Available with the taint of its state, and one that is Untrusted or that
// blockFrozen names Frozen. It takes no taint away: that needs a check of
// the record first.
func (pb *publication) taint(ctx context.Context, n *Node) error {
	pb.mu.Lock()
	defer pb.mu.Unlock()
	if !pb.done {
		return nil
	}
	return n.Ledger.update(ctx, func(tx *ledgerTx) error {
		blocks, err := tx.tx.Blocks(n.Record)
		if err != nil {
			return err
		}
		entries := slices.Clone(pb.entries)
		for i, e := range entries {
			j := slices.IndexFunc(blocks, func(b state.NamedBlock) bool { return b.Name == e.Name })
			switch {
			case j >= 0 && blocks[j].State != "Available":
				entries[i].State = blocks[j].State
			case j >= 0 && blocks[j].Untrusted || n.blockFrozen(e.Name):
				entries[i].Frozen = true
			}
		}
		return pb.send(ctx, pb.uid, entries)
	})
}

// onHost reports whether a was on the host at the last read, if any.
func (pb *publication) onHost(a netip.Addr) bool { return !pb.read || slices.Contains(pb.addrs, a) }

// send publishes entries for the Node with uid, unless they and uid are
// those of the last publication and the Publisher does not ask again.
func (pb *publication) send(ctx context.Context, uid types.UID, entries []publish.Entry) error {
	if pb.done && uid == pb.uid && slices.Equal(entries, pb.entries) && !pb.p.Again() {
		return nil
	}
	if err := pb.p.Publish(ctx, uid, entries); err != nil {
		return err
	}
	pb.done, pb.uid, pb.entries = true, uid, entries
	return nil
}

// owned returns the record of all whose last owner is node, or nil
// without one. A node with more than one record is not supported yet.
func owned(all []v1alpha1.EndpointOwnership, node string) (*v1alpha1.EndpointOwnership, error) {
	var mine []*v1alpha1.EndpointOwnership
	for i := range all {
		if ownedBy(&all[i], node) {
			mine = append(mine, &all[i])
		}
	}
	switch len(mine) {
	case 0:
		return nil, nil
	case 1:
		return mine[0], nil
	}
	return nil, endpoint.OneRecord(node, len(mine))
}

// ownedBy reports whether node is the last owner of eo.
func ownedBy(eo *v1alpha1.EndpointOwnership, node string) bool {
	o := eo.Spec.Owners
	return len(o) > 0 && o[len(o)-1].NodeName == node
}

// onlyRow3 reports whether err, from reconcileStart, is row 3's error
// alone: each step of the refusal succeeded.
func onlyRow3(err error) bool {
	if row, ok := err.(*RowError); ok {
		return row.Row == 3
	}
	joined, ok := err.(interface{ Unwrap() []error })
	return ok && len(joined.Unwrap()) == 1 && onlyRow3(joined.Unwrap()[0])
}

// ownedElsewhere returns the records, by name, that db holds with an acked
// generation and whose last owner in all is another machine on a node
// other than node (row 3, design L418). A record whose gen does not read
// is left out.
func ownedElsewhere(db *bolt.DB, all []v1alpha1.EndpointOwnership, node, machineUUID string) (eos []*v1alpha1.EndpointOwnership, err error) {
	err = state.View(db, func(tx *state.LocalTx) error {
		for _, r := range tx.Records() {
			i := slices.IndexFunc(all, func(x v1alpha1.EndpointOwnership) bool { return x.Name == r })
			if i < 0 {
				continue
			}
			o := all[i].Spec.Owners
			if g, err := tx.Gen(r); err == nil && g.AckedGen > 0 && len(o) > 0 &&
				o[len(o)-1].NodeName != node && o[len(o)-1].MachineUUID != machineUUID {
				eos = append(eos, &all[i])
			}
		}
		return nil
	})
	return eos, err
}

// watchOwned signals wake each time a record of node is made or changes,
// until ctx ends. A watch that fails or ends is opened again after period;
// the rounds' list covers that gap.
func watchOwned(ctx context.Context, s Store, node string, wake chan<- struct{}) {
	for {
		if ch, err := s.Watch(ctx, "", ""); err != nil {
			slog.Info("records not watched, retrying", "err", err)
		} else {
			for eo := range ch {
				if ownedBy(eo, node) {
					select {
					case wake <- struct{}{}:
					default:
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(period):
		}
	}
}
