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
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/watch"
	coreinformers "k8s.io/client-go/informers/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// inputName is the administrator's list of a managed namespace's relays.
const inputName = "voip-relays"

// relayInput returns the relays of an input ConfigMap, whose keys name
// them and whose values are "" or the comma-separated nodes they may run
// on. It leaves out an entry whose name is not a Pod name, which also
// keeps the ledger's own keys out, or whose node is not a hostname label.
func relayInput(cm *corev1.ConfigMap) (map[string][]string, []error) {
	notHostname := func(n string) bool { return n == "" || len(validation.IsValidLabelValue(n)) > 0 }
	relays := map[string][]string{}
	var errs []error
	for name, v := range cm.Data {
		if msgs := validation.IsDNS1123Subdomain(name); len(msgs) > 0 {
			errs = append(errs, fmt.Errorf("%s/%s: relay %q is not a Pod name: %s", cm.Namespace, cm.Name, name, strings.Join(msgs, "; ")))
			continue
		}
		var nodes []string
		if v != "" {
			nodes = strings.Split(v, ",")
		}
		if i := slices.IndexFunc(nodes, notHostname); i >= 0 {
			errs = append(errs, fmt.Errorf("%s/%s: relay %s has node %q, not a hostname", cm.Namespace, cm.Name, name, nodes[i]))
			continue
		}
		relays[name] = nodes
	}
	return relays, errs
}

// RelayObjects is what Relays uses of the Relay API; *kube.Relays is one.
type RelayObjects interface {
	List(ctx context.Context, ns string, opts metav1.ListOptions) (*v1alpha1.RelayList, error)
	Watch(ctx context.Context, ns string, opts metav1.ListOptions) (watch.Interface, error)
	UpdateStatus(ctx context.Context, rl *v1alpha1.Relay) (*v1alpha1.Relay, error)
}

// Relays creates the relay Pods of each managed namespace's Relay objects
// and voip-relays, in three steps: the ledger admits the name, the Pod is
// created with that name, and the ledger records the Pod's UID. A name in
// the ledger is never created again, and one left out of the input keeps
// its Pod.
type Relays struct {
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
	// The errors of each namespace's input logged since it last changed.
	leftOut map[string]map[string]bool
	// When stop last reported each reason/namespace.
	stopped map[string]time.Time
	// The token this process last wrote to each namespace's replaced
	// ledger, and when.
	tokens map[string]token
	// The relay names this process saw in each namespace's ledger.
	seen map[string]ledgerNames
}

// NewRelays returns the Relays whose Pods run pod. warn records a Warning
// Event.
func NewRelays(c kubernetes.Interface, objects RelayObjects, pod RelayPod, warn func(ctx context.Context, reason, message string) error, log *slog.Logger) *Relays {
	return &Relays{client: c, objects: objects, pod: pod, warn: warn, log: log,
		admitted: map[string]*corev1.Pod{}, logged: map[string]bool{}, leftOut: map[string]map[string]bool{},
		stopped: map[string]time.Time{}, tokens: map[string]token{}, seen: map[string]ledgerNames{}}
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
// Once the administrator confirms that token, l gets the marker back.
func (r *Relays) replaced(ctx context.Context, l *corev1.ConfigMap, why string) error {
	tok, ok := r.tokens[l.Namespace]
	if ok && tok.ledger == l.UID && tok.value == l.Data[tokenKey] {
		if l.Annotations[replacesAnnotation] != tok.value {
			return nil
		}
		l = l.DeepCopy()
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
// Pods changes, and every relayResync, until ctx ends. It returns a wait for
// what it started to end.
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
		for _, inf := range []cache.SharedIndexInformer{
			coreinformers.NewConfigMapInformer(r.client, ns, relayResync, cache.Indexers{}),
			cache.NewSharedIndexInformer(cache.ToListWatcherWithWatchListSemantics(lw, r.objects), &v1alpha1.Relay{}, relayResync, cache.Indexers{}),
			coreinformers.NewPodInformer(r.client, ns, relayResync, cache.Indexers{}),
		} {
			if _, err := inf.AddEventHandler(h); err != nil {
				return nil, err
			}
			informers = append(informers, inf)
		}
	}
	var wg sync.WaitGroup
	for _, inf := range informers {
		wg.Go(func() { inf.RunWithContext(ctx) })
	}
	wg.Go(func() {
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
	// A relay whose Pod fails keeps no other from its UID.
	return errors.Join(created, err, r.recordUIDs(ctx, l), r.report(ctx, l))
}

// admit writes each new relay of the input into the ledger l, the point
// from which its Pod is created, and creates the Pod before it writes the
// next. It returns the ledger as last written.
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
		if _, ok := l.Data[name]; ok {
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
		written, err := writeLedger(ctx, cms, next, name, "")
		if err != nil {
			return l, errors.Join(append(failed, err)...)
		}
		l = written
		key := l.Namespace + "/" + name
		r.admitted[key] = r.pod.pod(l.Namespace, name, relays[name], string(l.UID)+"/"+l.ResourceVersion)
		failed = append(failed, r.create(ctx, key))
	}
	return l, errors.Join(failed...)
}

// input returns the relays of ns: those of its voip-relays, then those of
// its Relay objects, which replace an entry of the same name. It is nil if
// ns has neither.
func (r *Relays) input(ctx context.Context, ns string) (map[string][]string, error) {
	objs, err := r.list(ctx, ns)
	if err != nil {
		return nil, err
	}
	in, err := r.client.CoreV1().ConfigMaps(ns).Get(ctx, inputName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	var relays map[string][]string
	if err == nil {
		var errs []error
		relays, errs = relayInput(in)
		logged := map[string]bool{}
		for _, err := range errs {
			if !r.leftOut[ns][err.Error()] {
				r.log.Warn("relay left out", "err", err)
			}
			logged[err.Error()] = true
		}
		r.leftOut[ns] = logged
	}
	if relays == nil && len(objs) > 0 {
		relays = map[string][]string{}
	}
	for _, o := range objs {
		relays[o.Name] = o.Spec.NodeNames
	}
	return relays, nil
}

// list returns the Relay objects of ns: none while the cluster lacks their
// CRD, which a helm upgrade alone does not install.
func (r *Relays) list(ctx context.Context, ns string) ([]v1alpha1.Relay, error) {
	objs, err := r.objects.List(ctx, ns, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		if r.once("NoRelayCRD") {
			r.log.Warn("no Relay objects are read until the relays CRD is applied", "err", err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return objs.Items, nil
}

// createAdmitted creates the Pods of the relays of ns that this process
// admitted, whatever the ledger is now: an admitted name is not given up.
func (r *Relays) createAdmitted(ctx context.Context, ns string) error {
	var errs []error
	for _, key := range slices.Sorted(maps.Keys(r.admitted)) {
		if r.admitted[key].Namespace == ns {
			errs = append(errs, r.create(ctx, key))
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

// recordUIDs writes into the ledger l the UID of each relay Pod it lacks.
// It creates no Pod: one admitted before a restart, or whose Create had no
// known outcome, may have been created and deleted.
func (r *Relays) recordUIDs(ctx context.Context, l *corev1.ConfigMap) error {
	for _, name := range slices.Sorted(maps.Keys(l.Data)) {
		v := l.Data[name]
		if v != "" && name != markerKey && name != tokenKey && !isUUID(v) && r.once("NotUUID "+l.Namespace+"/"+name) {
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
// admitted, and that is not waiting for its Create, what relayStatus finds.
func (r *Relays) report(ctx context.Context, l *corev1.ConfigMap) error {
	objs, err := r.list(ctx, l.Namespace)
	if err != nil {
		return err
	}
	pods, err := r.client.CoreV1().Pods(l.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	var errs []error
	for _, o := range objs {
		uid, ok := l.Data[o.Name]
		if !ok || r.admitted[l.Namespace+"/"+o.Name] != nil {
			continue
		}
		var pod *corev1.Pod
		if i := slices.IndexFunc(pods.Items, func(p corev1.Pod) bool {
			return p.Name == o.Name && (uid == "" || string(p.UID) == uid)
		}); i >= 0 {
			pod = &pods.Items[i]
		}
		st := relayStatus(o.Status, uid, pod)
		if equality.Semantic.DeepEqual(st, o.Status) {
			continue
		}
		o.Status = st
		_, err := r.objects.UpdateStatus(ctx, &o)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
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
	if c := meta.FindStatusCondition(st.Conditions, v1alpha1.RelayStopped); c != nil {
		if c.Reason != "NotCreated" || uid == "" {
			return st
		}
		// A Create with no known outcome made the Pod after all.
		meta.RemoveStatusCondition(&st.Conditions, v1alpha1.RelayStopped)
	}
	var reason, msg string
	switch {
	case pod == nil && uid == "":
		reason, msg = "NotCreated", "the ledger has no Pod UID and there is no Pod: it may have been created and deleted, so it is not created"
	case pod == nil:
		reason, msg = "PodGone", "Pod "+uid+" is gone"
	case pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded:
		reason, msg = "Pod"+string(pod.Status.Phase), pod.Status.Message
	default:
		return st
	}
	meta.SetStatusCondition(&st.Conditions, metav1.Condition{Type: v1alpha1.RelayStopped, Status: metav1.ConditionTrue, Reason: reason, Message: msg})
	return st
}
