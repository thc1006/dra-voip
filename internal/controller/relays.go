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

package controller

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/retry"

	"github.com/thc1006/dra-voip/internal/metrics"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// RelayObjects is what Relays uses of the Relay API; *kube.Relays is one.
type RelayObjects interface {
	List(ctx context.Context, ns string, opts metav1.ListOptions) (*v1alpha1.RelayList, error)
	Watch(ctx context.Context, ns string, opts metav1.ListOptions) (watch.Interface, error)
	UpdateStatus(ctx context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error)
}

// Relays creates the relay Pods of each managed namespace's Relay objects,
// in three steps: the ledger admits the name, the Pod is created with that
// name, and the ledger records the Pod's UID. A name in the ledger is never
// created again, and a deleted Relay leaves its Pod.
type Relays struct {
	// StartDeadline, if not 0, is how long a bound relay Pod may stay unprepared (D12).
	StartDeadline time.Duration
	// Records lists the blocks that the baseline build chooses from.
	Records Ownerships
	// MaxStarts, if not 0, is how many Pods a Relay gets before an abort stops it.
	MaxStarts int

	client  kubernetes.Interface
	objects RelayObjects
	pod     RelayPod
	warn    func(ctx context.Context, reason, message string) error
	log     *slog.Logger

	// The relays admitted by this process whose Pod is not created yet,
	// by namespace/name.
	admitted map[string]*corev1.Pod
	// What was logged once, by reason and relay.
	logged map[string]bool
	// When stop last reported each reason/namespace.
	stopped map[string]time.Time
	// The token this process last wrote to each namespace's replaced
	// ledger, and when.
	tokens map[string]token
	// The relay names this process saw in each namespace's ledger.
	seen map[string]ledgerNames
	// How long each relay Pod bound and unprepared was reported so, by
	// namespace and UID, and when each namespace was last reported.
	waiting  map[string]map[types.UID]time.Duration
	reported map[string]time.Time
	// The Pods that abort deleted and no Relay's status records yet, by
	// namespace/name.
	aborted map[string]*corev1.Pod
	// Start's informers, and the Pod store of each namespace.
	informers []cache.SharedIndexInformer
	pods      map[string]cache.Store

	mu sync.Mutex
	// The Pods whose next Ready observeFirstReady leaves out, by UID.
	ready map[types.UID]bool
}

// NewRelays returns the Relays whose Pods run pod. warn records a Warning
// Event.
func NewRelays(c kubernetes.Interface, objects RelayObjects, pod RelayPod, warn func(ctx context.Context, reason, message string) error, log *slog.Logger) *Relays {
	return &Relays{client: c, objects: objects, pod: pod, warn: warn, log: log,
		admitted: map[string]*corev1.Pod{}, logged: map[string]bool{},
		stopped: map[string]time.Time{}, tokens: map[string]token{}, seen: map[string]ledgerNames{},
		waiting: map[string]map[types.UID]time.Duration{}, reported: map[string]time.Time{}, aborted: map[string]*corev1.Pod{}, pods: map[string]cache.Store{}, ready: map[types.UID]bool{}}
}

// event logs msg and records it as a Warning Event.
func (r *Relays) event(ctx context.Context, reason, msg string) {
	r.log.Warn(msg, "reason", reason)
	if err := r.warn(ctx, reason, msg); err != nil {
		r.log.Warn("event not recorded", "reason", reason, "err", err)
	}
}

// stop reports that ns gets no new relay, at most once a minute for each
// reason. The relays admitted before are still created.
func (r *Relays) stop(ctx context.Context, ns, reason, why string) {
	key := reason + "/" + ns
	if time.Since(r.stopped[key]) < time.Minute {
		return
	}
	r.stopped[key] = time.Now()
	r.event(ctx, reason, fmt.Sprintf("%s: %s, so no relay is created there", ns, why))
}

// token is a LedgerReplaced the administrator is to confirm.
type token struct {
	ledger  types.UID
	value   string
	written time.Time
}

// replaced keeps ns from new relays while its ledger l is replaced. It
// writes a token to l, at most once a minute, unless l has the one this
// process wrote to it: a token from before a restart is never confirmed.
// Once the administrator confirms that token, l gets the marker back, and
// the UIDs of the namespace's Pods it lacks: the next voip-controller
// compares the two.
func (r *Relays) replaced(ctx context.Context, l *corev1.ConfigMap, why string) error {
	tok, ok := r.tokens[l.Namespace]
	if ok && tok.ledger == l.UID && tok.value == l.Data[tokenKey] {
		if l.Annotations[replacesAnnotation] != tok.value {
			return nil
		}
		pods, err := r.client.CoreV1().Pods(l.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return err
		}
		l = l.DeepCopy()
		for _, p := range pods.Items {
			// The chart's policy keeps any other value as it is, and takes
			// a new name only with its rules.
			if l.Data[p.Name] == "" {
				l.Data[p.Name] = string(p.UID)
				l.Annotations[rulesAnnotation] = r.pod.Rules
			}
		}
		l.Data[markerKey] = string(l.UID)
		delete(l.Data, tokenKey)
		delete(l.Annotations, replacesAnnotation)
		if _, err := r.client.CoreV1().ConfigMaps(l.Namespace).Update(ctx, l, metav1.UpdateOptions{}); err != nil {
			return err
		}
		// The names l lost are confirmed lost.
		r.remember(l)
		delete(r.tokens, l.Namespace)
		r.log.Info("replaced ledger confirmed", "namespace", l.Namespace, "ledger", l.UID)
		return nil
	}
	if time.Since(tok.written) < time.Minute {
		return nil
	}
	value := rand.Text()
	if _, err := writeLedger(ctx, r.client.CoreV1().ConfigMaps(l.Namespace), l, tokenKey, value); err != nil {
		return err
	}
	r.tokens[l.Namespace] = token{l.UID, value, time.Now()}
	r.event(ctx, "LedgerReplaced", fmt.Sprintf("%s: %s, so no relay is created there; once the relays it lost may be created again, annotate it %s=%s",
		l.Namespace, why, replacesAnnotation, value))
	return nil
}

// ledgerNames are the relay names of a ledger, by its UID.
type ledgerNames struct {
	ledger types.UID
	names  []string
}

// remember sets the names seen in the namespace of the ledger l to its
// relay names.
func (r *Relays) remember(l *corev1.ConfigMap) {
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(l.Data)), func(k string) bool { return k == markerKey || k == tokenKey })
	r.seen[l.Namespace] = ledgerNames{l.UID, names}
}

// lost returns the relay names the ledger l does not hold as it should:
// those seen in it before, or, on the first read in this process, those of
// a Pod that l lacks or holds under another UID.
func (r *Relays) lost(ctx context.Context, l *corev1.ConfigMap) ([]string, error) {
	if seen, ok := r.seen[l.Namespace]; ok {
		if seen.ledger != l.UID {
			return nil, nil
		}
		return slices.DeleteFunc(slices.Clone(seen.names), func(n string) bool {
			_, ok := l.Data[n]
			return ok
		}), nil
	}
	pods, err := r.client.CoreV1().Pods(l.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var lost []string
	for _, p := range pods.Items {
		if uid, ok := l.Data[p.Name]; !ok || uid != "" && uid != string(p.UID) {
			lost = append(lost, p.Name)
		}
	}
	slices.Sort(lost)
	return lost, nil
}

// relayResync is how often a namespace is synced when nothing changes,
// which also tries again what failed.
const relayResync = 30 * time.Second

// Start syncs each of namespaces when one of its ConfigMaps, Relays or
// Pods changes, and every relayResync, until ctx ends, and then records the
// Creates still refused. It returns a wait for what it started to end.
func (r *Relays) Start(ctx context.Context, namespaces []string) (func(), error) {
	if r.pod.DemoMedia {
		r.event(ctx, "RelayDemoMedia", "relays run with --demo-media: RTPengine starts without ConfirmStart, so production must not use it")
	}
	var mu sync.Mutex
	changed := map[string]bool{}
	wake := make(chan struct{}, 1)
	var informers []cache.SharedIndexInformer
	for _, ns := range namespaces {
		mark := func() {
			mu.Lock()
			changed[ns] = true
			mu.Unlock()
			select {
			case wake <- struct{}{}:
			default:
			}
		}
		h := cache.ResourceEventHandlerFuncs{AddFunc: func(any) { mark() }, UpdateFunc: func(_, _ any) { mark() }, DeleteFunc: func(any) { mark() }}
		lw := &cache.ListWatch{
			ListWithContextFunc: func(ctx context.Context, o metav1.ListOptions) (runtime.Object, error) {
				return r.objects.List(ctx, ns, o)
			},
			WatchFuncWithContext: func(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
				return r.objects.Watch(ctx, ns, o)
			},
		}
		pods := coreinformers.NewPodInformer(r.client, ns, relayResync, cache.Indexers{})
		r.pods[ns] = pods.GetStore()
		if _, err := pods.AddEventHandler(cache.ResourceEventHandlerFuncs{AddFunc: r.skipBound, UpdateFunc: r.observeFirstReady, DeleteFunc: r.forgetReady}); err != nil {
			return nil, err
		}
		for _, inf := range []cache.SharedIndexInformer{
			coreinformers.NewConfigMapInformer(r.client, ns, relayResync, cache.Indexers{}),
			cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, r.objects), &v1alpha1.Relay{}, relayResync, cache.Indexers{}),
			pods,
		} {
			if _, err := inf.AddEventHandler(h); err != nil {
				return nil, err
			}
			informers = append(informers, inf)
		}
	}
	r.informers = informers
	var wg sync.WaitGroup
	for _, inf := range informers {
		wg.Go(func() { inf.RunWithContext(ctx) })
	}
	wg.Go(func() {
		defer r.recordRefused(context.WithoutCancel(ctx))
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
			mu.Lock()
			todo := slices.Sorted(maps.Keys(changed))
			clear(changed)
			mu.Unlock()
			for _, ns := range todo {
				if err := r.sync(ctx, ns); err != nil {
					r.log.Warn("relays not synced", "namespace", ns, "err", err)
				}
			}
		}
	})
	return wg.Wait, nil
}

// Synced reports whether every informer of Start has listed its objects.
// Call it after Start.
func (r *Relays) Synced() bool {
	for _, inf := range r.informers {
		if !inf.HasSynced() {
			return false
		}
	}
	return true
}

// once is true the first time it is called with key.
func (r *Relays) once(key string) bool {
	if r.logged[key] {
		return false
	}
	r.logged[key] = true
	return true
}

// sync takes each relay of ns as far through the three steps as it goes.
// A ledger that is missing, or was replaced since the template was
// created, admits no relay.
func (r *Relays) sync(ctx context.Context, ns string) error {
	l, err := r.client.CoreV1().ConfigMaps(ns).Get(ctx, ledgerName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		r.stop(ctx, ns, "LedgerMissing", "the ledger "+ledgerName+" is missing")
		return r.createAdmitted(ctx, ns)
	}
	if err != nil {
		return err
	}
	_, err = r.client.ResourceV1().ResourceClaimTemplates(ns).Get(ctx, templateName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	hasTemplate := err == nil
	if marker, ok := l.Data[markerKey]; ok && marker != string(l.UID) || !ok && hasTemplate {
		why := fmt.Sprintf("the ledger %s has %s %q, not its UID %s", ledgerName, markerKey, marker, l.UID)
		return errors.Join(r.replaced(ctx, l, why), r.createAdmitted(ctx, ns))
	}
	lost, err := r.lost(ctx, l)
	if err != nil {
		return err
	}
	if len(lost) > 0 {
		why := fmt.Sprintf("the ledger %s lost %s", ledgerName, strings.Join(lost, ", "))
		return errors.Join(r.replaced(ctx, l, why), r.createAdmitted(ctx, ns))
	}
	r.remember(l)
	// The relays admitted before go first: a ledger write that admit
	// fails must not keep them from their Pods.
	created := r.createAdmitted(ctx, ns)
	l, err = r.admit(ctx, l, hasTemplate)
	r.remember(l)
	// A failed admit leaves out of l names it is still to write.
	if err == nil {
		r.warnInput(ctx, l)
	}
	// A relay whose Pod fails keeps no other from its UID.
	return errors.Join(created, err, r.recordUIDs(ctx, l), r.report(ctx, l))
}

// admit writes each new relay of the input into the ledger l, the point
// from which its Pod is created, and creates the Pod before it writes the
// next. A relay whose Create was refused is admitted again. It returns the
// ledger as last written.
func (r *Relays) admit(ctx context.Context, l *corev1.ConfigMap, hasTemplate bool) (*corev1.ConfigMap, error) {
	cms := r.client.CoreV1().ConfigMaps(l.Namespace)
	relays, err := r.input(ctx, l.Namespace)
	if relays == nil || err != nil {
		return l, err
	}
	if !hasTemplate {
		started, err := startTemplate(ctx, r.client, l)
		if err != nil {
			return l, err
		}
		l = started
	}
	var failed []error
	for _, name := range slices.Sorted(maps.Keys(relays)) {
		if v, ok := l.Data[name]; ok && v != createRefused {
			continue
		}
		place, err := r.place(ctx, l.Namespace, relays[name])
		if err != nil {
			failed = append(failed, fmt.Errorf("relay %s: %w", name, err))
			continue
		}
		// After an upgrade that changes these rules, the ledger refuses a
		// name from the old controller, whose Create they would refuse.
		next := l
		if l.Annotations[rulesAnnotation] != r.pod.Rules {
			next = l.DeepCopy()
			if next.Annotations == nil {
				next.Annotations = map[string]string{}
			}
			next.Annotations[rulesAnnotation] = r.pod.Rules
		}
		// A cancel between the two would leave the name with no Pod.
		if err := ctx.Err(); err != nil {
			return l, errors.Join(append(failed, err)...)
		}
		actx := context.WithoutCancel(ctx)
		written, err := writeLedger(actx, cms, next, name, "")
		if err != nil {
			return l, errors.Join(append(failed, err)...)
		}
		l = written
		key := l.Namespace + "/" + name
		pod := r.pod.pod(l.Namespace, name, relays[name], string(l.UID)+"/"+l.ResourceVersion)
		place(pod)
		r.admitted[key] = pod
		failed = append(failed, r.create(actx, key))
	}
	return l, errors.Join(failed...)
}

// input returns the relays that the Relay objects of ns ask for, each
// with its nodes, or nil if there are none.
func (r *Relays) input(ctx context.Context, ns string) (map[string][]string, error) {
	objs, err := r.objects.List(ctx, ns, metav1.ListOptions{})
	if err != nil || len(objs.Items) == 0 {
		return nil, err
	}
	relays := map[string][]string{}
	for _, o := range objs.Items {
		if c := meta.FindStatusCondition(o.Status.Conditions, v1alpha1.RelayStopped); c != nil && c.Reason == "StartAborted" {
			continue
		}
		relays[podName(o)] = o.Spec.NodeNames
	}
	return relays, nil
}

// warnInput records one Warning Event for the namespace of ledger l when
// its voip-relays, which releases before the Relay read, names a relay
// that l lacks and no Relay asks for: that relay is not created.
func (r *Relays) warnInput(ctx context.Context, l *corev1.ConfigMap) {
	key := "VoipRelaysIgnored " + l.Namespace
	if r.logged[key] {
		return
	}
	cm, err := r.client.CoreV1().ConfigMaps(l.Namespace).Get(ctx, "voip-relays", metav1.GetOptions{})
	if err != nil {
		return
	}
	var left []string
	for _, name := range slices.Sorted(maps.Keys(cm.Data)) {
		if _, ok := l.Data[name]; !ok {
			left = append(left, name)
		}
	}
	if len(left) == 0 {
		return
	}
	// A Relay created since admit's List is not in l: the next sync admits it.
	relays, err := r.input(ctx, l.Namespace)
	if err != nil {
		return
	}
	left = slices.DeleteFunc(left, func(name string) bool {
		_, ok := relays[name]
		return ok
	})
	if len(left) == 0 {
		return
	}
	r.logged[key] = true
	r.event(ctx, "VoipRelaysIgnored", fmt.Sprintf("%s: voip-relays names %s, which this release does not read: ask for each with a Relay", l.Namespace, strings.Join(left, ", ")))
}

// podName is the name of Relay o's current Pod: its own, or <name>.<n>
// once n-1 of its Pods were aborted.
func podName(o v1alpha1.Relay) string {
	if len(o.Status.AbortedPodUIDs) == 0 {
		return o.Name
	}
	return fmt.Sprintf("%s.%d", o.Name, len(o.Status.AbortedPodUIDs)+1)
}

// createAdmitted creates the Pods of the relays of ns that this process
// admitted, whatever the ledger is now: an admitted name is not given up.
// Once ctx ends it sends no more: the API server refused each before, so
// recordRefused leaves them to the next voip-controller.
func (r *Relays) createAdmitted(ctx context.Context, ns string) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(r.admitted)) {
		if ctx.Err() == nil && r.admitted[key].Namespace == ns {
			// A cancel would leave the Create with no known outcome.
			errs = append(errs, r.create(context.WithoutCancel(ctx), key))
		}
	}
	return errors.Join(errs...)
}

// create sends the Create of the admitted relay key. The relay stays
// admitted, to be sent again, only after the API server refused it.
func (r *Relays) create(ctx context.Context, key string) error {
	pod := r.admitted[key]
	_, err := r.client.CoreV1().Pods(pod.Namespace).Create(ctx, pod, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		// Only a 4xx status shows that nothing was written. After any
		// other error the Pod may exist: recordUIDs looks for it.
		var status apierrors.APIStatus
		if !errors.As(err, &status) || status.Status().Code/100 != 4 {
			r.log.Warn("relay's Create has no known outcome; it is not sent again", "namespace", pod.Namespace, "relay", pod.Name, "err", err)
			delete(r.admitted, key)
		}
		return err
	}
	r.log.Info("relay created", "namespace", pod.Namespace, "relay", pod.Name, "admittedBy", pod.Annotations[admittedByAnnotation])
	delete(r.admitted, key)
	return nil
}

// recordRefused writes createRefused into the ledger for each relay still
// admitted, unless its ledger was replaced or has a value for it: the API
// server refused its Create, and this process sends it no more.
func (r *Relays) recordRefused(ctx context.Context) {
	for _, key := range slices.Sorted(maps.Keys(r.admitted)) {
		pod := r.admitted[key]
		// Another writer may update the ledger between the Get and the Update.
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error { return r.recordRefusal(ctx, pod) })
		if err != nil {
			r.log.Warn("relay's refused Create not recorded", "namespace", pod.Namespace, "relay", pod.Name, "err", err)
		}
	}
}

// recordRefusal is recordRefused for the one relay of pod.
func (r *Relays) recordRefusal(ctx context.Context, pod *corev1.Pod) error {
	cms := r.client.CoreV1().ConfigMaps(pod.Namespace)
	l, err := cms.Get(ctx, ledgerName, metav1.GetOptions{})
	if err != nil {
		return err
	}
	v, ok := l.Data[pod.Name]
	if !ok || v != "" || !strings.HasPrefix(pod.Annotations[admittedByAnnotation], string(l.UID)+"/") {
		return nil
	}
	if _, err := writeLedger(ctx, cms, l, pod.Name, createRefused); err != nil {
		return err
	}
	r.log.Info("relay's refused Create recorded", "namespace", pod.Namespace, "relay", pod.Name)
	return nil
}

// recordUIDs writes into the ledger l the UID of each relay Pod it lacks.
// It creates no Pod: one admitted before a restart, or whose Create had no
// known outcome, may have been created and deleted.
func (r *Relays) recordUIDs(ctx context.Context, l *corev1.ConfigMap) error {
	for _, name := range slices.Sorted(maps.Keys(l.Data)) {
		v := l.Data[name]
		if v != "" && v != createRefused && name != markerKey && name != tokenKey && !isUUID(v) && r.once("NotUUID "+l.Namespace+"/"+name) {
			r.log.Warn("relay's ledger value is not a UUID; it is not created again", "namespace", l.Namespace, "relay", name, "value", v)
		}
		if v != "" || r.admitted[l.Namespace+"/"+name] != nil {
			continue
		}
		pod, err := r.client.CoreV1().Pods(l.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			if r.once("RelayNotCreated " + l.Namespace + "/" + name) {
				r.event(ctx, "RelayNotCreated", fmt.Sprintf("%s/%s is in the ledger with no Pod UID and has no Pod: "+
					"it is not created, since it may have been created and deleted", l.Namespace, name))
			}
			continue
		}
		if err != nil {
			return err
		}
		if l, err = writeLedger(ctx, r.client.CoreV1().ConfigMaps(l.Namespace), l, name, string(pod.UID)); err != nil {
			return err
		}
	}
	return nil
}

// isUUID is true for a UUID in the form the API server writes a UID in.
func isUUID(s string) bool {
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

// report writes into the status of each Relay of ns that the ledger l
// admitted, and that is not waiting for its Create, what relayStatus finds,
// unless it aborts the Relay's Pod. It deletes the aborted Pods left.
func (r *Relays) report(ctx context.Context, l *corev1.ConfigMap) error {
	ns := l.Namespace
	// The Relays come from the API: report writes their status, and the
	// informer could hold a copy older than the one input listed.
	objs, err := r.objects.List(ctx, ns, metav1.ListOptions{})
	if err != nil {
		return err
	}
	pods, err := r.listPods(ctx, ns)
	if err != nil {
		return err
	}
	// A report adds at most one resync period to a wait: while the API
	// server cannot be read, no Pod gets nearer its deadline.
	now := time.Now()
	step := min(now.Sub(r.reported[ns]), relayResync)
	r.reported[ns] = now
	waiting := map[types.UID]time.Duration{}
	defer func() { r.waiting[ns] = waiting }()
	var errs []error
	for _, o := range objs.Items {
		for _, p := range pods {
			if p.DeletionTimestamp == nil && slices.Contains(o.Status.AbortedPodUIDs, string(p.UID)) {
				errs = append(errs, r.deletePod(ctx, p))
			}
		}
		name := podName(o)
		uid, ok := l.Data[name]
		if !ok || uid == createRefused || r.admitted[ns+"/"+name] != nil {
			continue
		}
		if p := r.aborted[ns+"/"+name]; p != nil && isPod(p, name, uid) {
			errs = append(errs, r.recordAbort(ctx, o, p))
			continue
		}
		pod, err := r.find(ctx, pods, ns, o, uid)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if r.StartDeadline > 0 && unprepared(pod) {
			waited, ok := r.waiting[ns][pod.UID]
			if ok {
				waited += step
			}
			waiting[pod.UID] = waited
			if waited >= r.StartDeadline {
				// After an API server outage the informer may still hold
				// the Pod as it was before.
				if pod, err = r.get(ctx, ns, name, string(pod.UID)); err != nil {
					errs = append(errs, err)
					continue
				}
				if unprepared(pod) {
					errs = append(errs, r.abort(ctx, o, pod))
					continue
				}
			}
		}
		st := relayStatus(o.Status, uid, pod)
		if equality.Semantic.DeepEqual(st, o.Status) {
			continue
		}
		o.Status = st
		_, err = r.objects.UpdateStatus(ctx, &o)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// listPods returns the Pods of ns from Start's informer, or from the API
// before Start.
func (r *Relays) listPods(ctx context.Context, ns string) ([]*corev1.Pod, error) {
	var pods []*corev1.Pod
	s, ok := r.pods[ns]
	if !ok {
		pl, err := r.client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		for i := range pl.Items {
			pods = append(pods, &pl.Items[i])
		}
		return pods, nil
	}
	for _, p := range s.List() {
		pods = append(pods, p.(*corev1.Pod))
	}
	return pods, nil
}

// find returns the current Pod of Relay o, with the UID uid if set, from
// pods, or from the API when Start's informer has not seen it yet. It
// returns nil when there is no such Pod, or when it is not in pods and
// relayStatus would keep o's Stopped with it too.
func (r *Relays) find(ctx context.Context, pods []*corev1.Pod, ns string, o v1alpha1.Relay, uid string) (*corev1.Pod, error) {
	name := podName(o)
	if i := slices.IndexFunc(pods, func(p *corev1.Pod) bool { return isPod(p, name, uid) }); i >= 0 {
		return pods[i], nil
	}
	if _, ok := r.pods[ns]; !ok || keepsStopped(o.Status, uid, false) {
		return nil, nil
	}
	return r.get(ctx, ns, name, uid)
}

// get returns the Pod name of ns, with the UID uid if set, from the API,
// or nil when there is no such Pod.
func (r *Relays) get(ctx context.Context, ns, name, uid string) (*corev1.Pod, error) {
	p, err := r.client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) || err == nil && !isPod(p, name, uid) {
		return nil, nil
	}
	return p, err
}

// isPod is true for the Pod name, with the UID uid if set.
func isPod(p *corev1.Pod, name, uid string) bool {
	return p.Name == name && (uid == "" || string(p.UID) == uid)
}

// unprepared is true for a Pending Pod bound to a node, not being deleted,
// whose sandbox is not ready: the kubelet makes it only once its claims
// are prepared, before any image pull (kuberuntime_manager.go L1718).
func unprepared(p *corev1.Pod) bool {
	if p == nil || p.Spec.NodeName == "" || p.DeletionTimestamp != nil || p.Status.Phase != corev1.PodPending {
		return false
	}
	return !slices.ContainsFunc(p.Status.Conditions, func(c corev1.PodCondition) bool {
		return c.Type == corev1.PodReadyToStartContainers && c.Status == corev1.ConditionTrue
	})
}

// abort deletes the Pod pod of Relay o and records that it did not start in
// time. A pod that changed since it was read may be prepared: it is kept,
// for the next sync to read again.
func (r *Relays) abort(ctx context.Context, o v1alpha1.Relay, pod *corev1.Pod) error {
	// A cancel between the two would leave the delete unrecorded.
	ctx = context.WithoutCancel(ctx)
	asRead := &metav1.Preconditions{UID: &pod.UID, ResourceVersion: &pod.ResourceVersion}
	err := r.client.CoreV1().Pods(pod.Namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{Preconditions: asRead})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	if err != nil {
		return err
	}
	r.aborted[pod.Namespace+"/"+pod.Name] = pod
	return r.recordAbort(ctx, o, pod)
}

// recordAbort records in Relay o's status that abort deleted its Pod pod,
// which makes the Relay's next Pod current, or stops the Relay after
// MaxStarts Pods.
func (r *Relays) recordAbort(ctx context.Context, o v1alpha1.Relay, pod *corev1.Pod) error {
	o.Status.AbortedPodUIDs = append(slices.Clone(o.Status.AbortedPodUIDs), string(pod.UID))
	o.Status.PodUID, o.Status.ClaimName = "", ""
	next := podName(o) + " is created next"
	if n := len(o.Status.AbortedPodUIDs); r.MaxStarts > 0 && n >= r.MaxStarts {
		next = fmt.Sprintf("the relay is stopped after %d starts", n)
		meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue,
			Reason: "StartAborted", Message: fmt.Sprintf("none of its %d Pods was prepared within %s", n, r.StartDeadline)})
	}
	if _, err := r.objects.UpdateStatus(ctx, &o); err != nil {
		return err
	}
	delete(r.aborted, pod.Namespace+"/"+pod.Name)
	metrics.RelayStartsTimedOut.Inc()
	r.event(ctx, "RelayStartAborted", fmt.Sprintf("%s/%s, bound to %s, was not prepared within %s: it is deleted, and %s",
		pod.Namespace, pod.Name, pod.Spec.NodeName, r.StartDeadline, next))
	return nil
}

// deletePod deletes p, if it still has its UID.
func (r *Relays) deletePod(ctx context.Context, p *corev1.Pod) error {
	err := r.client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: metav1.NewUIDPreconditions(string(p.UID))})
	if apierrors.IsNotFound(err) || apierrors.IsConflict(err) {
		return nil
	}
	return err
}

// podGone is the message of the condition Stopped of a relay whose Pod of
// UID uid is gone.
func podGone(uid string) string { return "Pod " + uid + " is gone" }

// keepsStopped is true when st has a Stopped that relayStatus keeps for the
// ledger's Pod UID uid. other says that the Pod found has another UID.
func keepsStopped(st v1alpha1.RelayStatus, uid string, other bool) bool {
	c := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped)
	switch {
	case c == nil:
		return false
	case uid == "":
		return true
	// A Create with no known outcome made the Pod after all.
	case c.Reason == "NotCreated":
		return false
	// An earlier controller took create-refused for a Pod UID that is
	// gone; the relay was admitted again since, with uid.
	case c.Reason == "PodGone" && !other:
		return c.Message == podGone(uid)
	}
	return true
}

// relayStatus adds to old the Pod UID uid of the ledger, the claim of pod,
// and the condition Stopped once pod ended, or is nil: the Pod is gone, or
// was never created and never will be. What old holds is kept, but for a
// NotCreated that the ledger's UID disproves.
func relayStatus(old v1alpha1.RelayStatus, uid string, pod *corev1.Pod) v1alpha1.RelayStatus {
	st := *old.DeepCopy()
	if st.PodUID == "" && isUUID(uid) {
		st.PodUID = uid
	}
	if pod != nil && st.ClaimName == "" {
		for _, c := range pod.Status.ResourceClaimStatuses {
			if c.Name == requestName && c.ResourceClaimName != nil {
				st.ClaimName = *c.ResourceClaimName
			}
		}
	}
	if keepsStopped(st, uid, pod != nil && string(pod.UID) != uid) {
		return st
	}
	var reason, msg string
	switch {
	case pod == nil && uid == "":
		reason, msg = "NotCreated", "the ledger has no Pod UID and there is no Pod: it may have been created and deleted, so it is not created"
	case pod == nil:
		reason, msg = "PodGone", podGone(uid)
	case pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded:
		reason, msg = "Pod"+string(pod.Status.Phase), pod.Status.Message
	default:
		meta.RemoveStatusCondition(&st.Conditions, v1alpha1.RelayStopped)
		return st
	}
	meta.SetStatusCondition(&st.Conditions, metav1.Condition{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: reason, Message: msg})
	return st
}
