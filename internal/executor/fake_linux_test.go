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
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/binrpc"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// fakeCtl answers the RPCs of the executor as Kamailio does, from tables
// of string values and the nodes of its sets, which it loads from db, but
// for the row of the URL bad, and not while it has one whose URL is cut,
// for which connect fails too; with once, the reloads after that fail. A
// node whose URL is down answers no ping, and one that is idle Kamailio
// disabled for a while. fail makes a method fail, reply replaces its
// answer, lose makes writes succeed without a change, calls lists each
// call, and hook runs before each.
type fakeCtl struct {
	tables map[string]map[string]string
	shv    map[string]int
	db     *fakeDB
	nodes  []Row
	bad    string
	once   bool
	cut    map[string]bool
	down   map[string]bool
	idle   map[string]bool
	fail   map[string]error
	reply  map[string][]binrpc.Value
	lose   bool
	calls  []string
	hook   func()
}

func newCtl() *fakeCtl {
	db := &fakeDB{rows: []Row{{SetID: 7, URL: "udp:10.0.0.1:2223"}}}
	return &fakeCtl{tables: map[string]map[string]string{"cand": {}, "admb": {}, "adme": {}, "evo": {}, "evt": {}, "endc": {}, "dels": {}, "tok": {"token": "tok-1", "boot": "tok-1"}}, shv: map[string]int{"auth_ready": 1, "swept": 1},
		db: db, nodes: slices.Clone(db.rows), idle: map[string]bool{}, fail: map[string]error{}, reply: map[string][]binrpc.Value{}}
}

// fakeDB is the set database of the tests; Put and Delete fail for the URL
// fail, and every call while down. Put calls wrote, if set.
type fakeDB struct {
	rows  []Row
	fail  string
	down  bool
	wrote func()
}

var errDB = errors.New("the set database is down")

func (d *fakeDB) Rows(context.Context) ([]Row, error) {
	if d.down {
		return nil, errDB
	}
	return slices.Clone(d.rows), nil
}

func (d *fakeDB) Put(_ context.Context, row Row) error {
	if d.down || row.URL == d.fail {
		return errDB
	}
	if d.wrote != nil {
		d.wrote()
	}
	for i, r := range d.rows {
		if r.SetID == row.SetID && r.URL == row.URL {
			d.rows[i] = row
			return nil
		}
	}
	d.rows = append(d.rows, row)
	return nil
}

func (d *fakeDB) Delete(_ context.Context, row Row) error {
	if d.down || row.URL == d.fail {
		return errDB
	}
	d.rows = slices.DeleteFunc(d.rows, func(r Row) bool { return r.SetID == row.SetID && r.URL == row.URL })
	return nil
}

func (f *fakeCtl) Call(_ context.Context, method string, params ...any) ([]binrpc.Value, error) {
	f.calls = append(f.calls, strings.TrimSpace(fmt.Sprintln(append([]any{method}, params...)...)))
	if f.hook != nil {
		f.hook()
	}
	if err := f.fail[method]; err != nil {
		return nil, err
	}
	if r, ok := f.reply[method]; ok {
		return r, nil
	}
	str := func(i int) string { return params[i].(string) }
	switch method {
	case "htable.sets":
		if !f.lose {
			f.tables[str(0)][str(1)] = str(2)
		}
		return nil, nil
	case "htable.delete":
		if _, ok := f.tables[str(0)][str(1)]; !ok {
			return nil, &binrpc.Fault{Code: 404, Message: "Key not found in htable."}
		}
		if !f.lose {
			delete(f.tables[str(0)], str(1))
		}
		return nil, nil
	case "htable.flush":
		if !f.lose {
			clear(f.tables[str(0)])
		}
		return nil, nil
	case "htable.seti":
		f.tables[str(0)][str(1)] = strconv.Itoa(params[2].(int))
		return nil, nil
	case "htable.get":
		v, ok := f.tables[str(0)][str(1)]
		if !ok {
			return nil, &binrpc.Fault{Code: 500, Message: "Key name doesn't exist in htable."}
		}
		item := binrpc.Value{Kind: binrpc.Struct, Name: "item", Members: []binrpc.Value{
			{Kind: binrpc.Str, Name: "name", Str: str(1)}, value(str(0), v)}}
		return []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{item}}}, nil
	case "htable.dump":
		// One slot holds every key.
		var items []binrpc.Value
		for _, k := range slices.Sorted(maps.Keys(f.tables[str(0)])) {
			items = append(items, binrpc.Value{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Str, Name: "name", Str: k},
				value(str(0), f.tables[str(0)][k])}})
		}
		if len(items) == 0 {
			return nil, nil
		}
		return []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Int, Name: "entry"},
			{Kind: binrpc.Int, Name: "size", Int: int32(len(items))}, {Kind: binrpc.Struct, Name: "slot", Members: items}}}}, nil
	case "dlg.list":
		return nil, nil
	case "tm.cancel", "dlg.end_dlg", "permissions.addressReload":
		return nil, nil
	case "pv.shvSet":
		if !f.lose {
			f.shv[str(0)] = params[2].(int)
		}
		return nil, nil
	case "rtpengine.reload":
		if slices.ContainsFunc(f.nodes, func(n Row) bool { return f.cut[n.URL] }) {
			return nil, &binrpc.Fault{Code: 500, Message: "Too short reload interval - try later"}
		}
		f.nodes = slices.DeleteFunc(slices.Clone(f.db.rows), func(r Row) bool { return r.URL == f.bad })
		if f.once {
			f.fail[method] = &binrpc.Fault{Code: 500, Message: "Too short reload interval - try later"}
		}
		return nil, nil
	case "rtpengine.enable":
		// Every node of the URL changes, in any set. With 1, a member that
		// does not answer the ping is idle.
		found := false
		for i, n := range f.nodes {
			if n.URL == str(0) {
				found = true
				f.nodes[i].Disabled = params[1].(int) == 0
			}
		}
		if !found {
			return nil, &binrpc.Fault{Code: 404, Message: "Instance not found"}
		}
		if params[1].(int) == 1 {
			f.idle[str(0)] = f.down[str(0)]
		}
		return nil, nil
	case "rtpengine.show":
		var v []binrpc.Value
		for _, n := range f.nodes {
			if str(0) != "all" && str(0) != n.URL {
				continue
			}
			disabled, active := 0, 1
			if n.Disabled {
				disabled = 1
			}
			if n.Disabled || f.idle[n.URL] {
				active = 0
			}
			v = append(v, binrpc.Value{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Str, Name: "url", Str: n.URL},
				{Kind: binrpc.Int, Name: "set", Int: n.SetID}, {Kind: binrpc.Int, Name: "disabled", Int: int32(disabled)},
				{Kind: binrpc.Int, Name: "active", Int: int32(active)}}})
		}
		return v, nil
	case "pv.shvGet":
		return []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Str, Name: "name", Str: str(0)},
			{Kind: binrpc.Str, Name: "type", Str: "int"}, {Kind: binrpc.Int, Name: "value", Int: int32(f.shv[str(0)])}}}}, nil
	}
	return nil, &binrpc.Fault{Code: 500, Message: "command " + method + " not found"}
}

// value is the value v of a key of table as Kamailio answers it: an int
// if it reads as an integer, but in cand and endc, where the executor
// writes only strings.
func value(table, v string) binrpc.Value {
	if n, err := strconv.Atoi(v); err == nil && table != "cand" && table != "endc" {
		return binrpc.Value{Kind: binrpc.Int, Name: "value", Int: int32(n)}
	}
	return binrpc.Value{Kind: binrpc.Str, Name: "value", Str: v}
}

// onCall runs f before each call of ctl that starts with prefix.
func onCall(ctl *fakeCtl, prefix string, f func()) {
	ctl.hook = func() {
		if strings.HasPrefix(ctl.calls[len(ctl.calls)-1], prefix) {
			f()
		}
	}
}

// failOn makes each call of ctl that starts with prefix fail with err.
func failOn(ctl *fakeCtl, prefix string, err error) {
	method, _, _ := strings.Cut(prefix, " ")
	ctl.hook = func() {
		delete(ctl.fail, method)
		if strings.HasPrefix(ctl.calls[len(ctl.calls)-1], prefix) {
			ctl.fail[method] = err
		}
	}
}

// killed is the panic of a hook that ends the executor in a call.
type killed struct{}

// tickKilled runs a tick of e and reports whether a hook ended e in it.
func tickKilled(t *testing.T, e *Executor) (ended bool) {
	t.Helper()
	defer func() {
		p := recover()
		if _, ended = p.(killed); p != nil && !ended {
			panic(p)
		}
	}()
	_ = e.reconcile(t.Context())
	return false
}

// evidence gives tuple k of evo the value n, and its two times in evt.
func evidence(ctl *fakeCtl, k string, n int) {
	ctl.tables["evo"][k] = strconv.Itoa(n)
	ctl.tables["evt"][k+":b"], ctl.tables["evt"][k+":r"] = "0", "1765560000"
}

// writes returns the calls that change Kamailio.
func (f *fakeCtl) writes() []string {
	var w []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "htable.get") && !strings.HasPrefix(c, "htable.dump") && !strings.HasPrefix(c, "pv.shvGet") &&
			!strings.HasPrefix(c, "rtpengine.show") && c != "dlg.list" {
			w = append(w, c)
		}
	}
	return w
}

// fakeAPI holds the ControlTerm, the SetAuthorities by name, the
// RelayEpochs and the EndpointOwnerships of the tests, counts the gets of
// the ControlTerm and the lists of SetAuthorities and of RelayEpochs, and
// keeps the reasons and messages of the Warning Events and, in notes and
// noted, of the Normal ones; set is set-7, warnErr fails each Warning Event, and
// epochErr each UpdateStatus of a RelayEpoch.
type fakeAPI struct {
	term     v1alpha1.ControlTerm
	sets     map[string]*v1alpha1.SetAuthority
	set      *v1alpha1.SetAuthority
	epochs   []v1alpha1.RelayEpoch
	eos      []v1alpha1.EndpointOwnership
	eosErr   error // of a List of eos
	listErr  error
	termGets int
	setLists int
	setsErr  error
	setsNext string // the continue token of a list of sets
	lists    int
	answers  int
	warnings []string
	messages []string
	warnErr  error
	notes    []string
	noted    []string
	epochErr error
	ackErr   error // of a status write of sets
}

func (f *fakeAPI) note(_ context.Context, reason, message string) error {
	f.notes = append(f.notes, reason)
	f.noted = append(f.noted, message)
	return nil
}

func (f *fakeAPI) warn(_ context.Context, reason, message string) error {
	f.warnings = append(f.warnings, reason)
	f.messages = append(f.messages, message)
	return f.warnErr
}

type fakeTerms struct{ *fakeAPI }

func (f fakeTerms) Get(_ context.Context, name string) (*v1alpha1.ControlTerm, error) {
	f.termGets++
	if name != f.term.Name {
		return nil, fmt.Errorf("no ControlTerm %s", name)
	}
	return f.term.DeepCopy(), nil
}

func (f fakeTerms) UpdateStatus(_ context.Context, ct *v1alpha1.ControlTerm) (*v1alpha1.ControlTerm, error) {
	f.term.Status = ct.Status
	return f.term.DeepCopy(), nil
}

type fakeSets struct{ *fakeAPI }

func (f fakeSets) Get(_ context.Context, name string) (*v1alpha1.SetAuthority, error) {
	sa, ok := f.sets[name]
	if !ok {
		return nil, fmt.Errorf("no SetAuthority %s", name)
	}
	return sa.DeepCopy(), nil
}

func (f fakeSets) List(context.Context, metav1.ListOptions) (*v1alpha1.SetAuthorityList, error) {
	f.setLists++
	if f.setsErr != nil {
		return nil, f.setsErr
	}
	l := &v1alpha1.SetAuthorityList{ListMeta: metav1.ListMeta{Continue: f.setsNext}}
	for _, name := range slices.Sorted(maps.Keys(f.sets)) {
		l.Items = append(l.Items, *f.sets[name].DeepCopy())
	}
	return l, nil
}

func (f fakeSets) UpdateStatus(_ context.Context, sa *v1alpha1.SetAuthority) (*v1alpha1.SetAuthority, error) {
	if f.ackErr != nil {
		return nil, f.ackErr
	}
	cur, ok := f.sets[sa.Name]
	if !ok || sa.Spec != cur.Spec || sa.ResourceVersion != cur.ResourceVersion {
		return nil, fmt.Errorf("conflict: %s changed", sa.Name)
	}
	cur.Status, cur.ResourceVersion = sa.Status, cur.ResourceVersion+"+"
	return cur.DeepCopy(), nil
}

// sets returns the SetAuthorities of api.
func sets(t *testing.T, api *fakeAPI) []v1alpha1.SetAuthority {
	t.Helper()
	l, err := fakeSets{api}.List(t.Context(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return l.Items
}

var (
	_ Ctl            = (*fakeCtl)(nil)
	_ Database       = (*fakeDB)(nil)
	_ SetAuthorities = fakeSets{}
)

// TestFakeCtl checks that the fake answers htable.get as Kamailio 6.1.6
// does: the value under item, and fault 500 for a missing key.
func TestFakeCtl(t *testing.T) {
	ctl := newCtl()
	if _, err := ctl.Call(t.Context(), "htable.get", "cand", "7"); err == nil {
		t.Error("htable.get of a missing key did not fail")
	}
	_, _ = ctl.Call(t.Context(), "htable.sets", "cand", "7", "1:0::")
	v, err := ctl.Call(t.Context(), "htable.get", "cand", "7")
	want := []binrpc.Value{{Kind: binrpc.Struct, Members: []binrpc.Value{{Kind: binrpc.Struct, Name: "item", Members: []binrpc.Value{
		{Kind: binrpc.Str, Name: "name", Str: "7"}, {Kind: binrpc.Str, Name: "value", Str: "1:0::"}}}}}}
	if err != nil || !reflect.DeepEqual(v, want) {
		t.Errorf("htable.get after htable.sets: %+v, %v; want %+v", v, err, want)
	}
}

type fakeEpochs struct{ *fakeAPI }

func (f fakeEpochs) List(context.Context, metav1.ListOptions) (*v1alpha1.RelayEpochList, error) {
	f.lists++
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &v1alpha1.RelayEpochList{Items: slices.Clone(f.epochs)}, nil
}

func (f fakeEpochs) UpdateStatus(_ context.Context, re *v1alpha1.RelayEpoch) (*v1alpha1.RelayEpoch, error) {
	if f.epochErr != nil {
		return nil, f.epochErr
	}
	for i := range f.epochs {
		if f.epochs[i].Name == re.Name {
			f.epochs[i].Status = re.Status
			f.answers++
			return re, nil
		}
	}
	return nil, fmt.Errorf("no RelayEpoch %s", re.Name)
}

type fakeEOs struct{ *fakeAPI }

func (f fakeEOs) List(context.Context, metav1.ListOptions) (*v1alpha1.EndpointOwnershipList, error) {
	if f.eosErr != nil {
		return nil, f.eosErr
	}
	l := &v1alpha1.EndpointOwnershipList{}
	for _, eo := range f.eos {
		l.Items = append(l.Items, *eo.DeepCopy())
	}
	return l, nil
}

func (f fakeEOs) UpdateStatus(_ context.Context, eo *v1alpha1.EndpointOwnership) (*v1alpha1.EndpointOwnership, error) {
	for i := range f.eos {
		if f.eos[i].Name == eo.Name {
			f.eos[i].Status = eo.Status
			return f.eos[i].DeepCopy(), nil
		}
	}
	return nil, fmt.Errorf("no EndpointOwnership %s", eo.Name)
}
