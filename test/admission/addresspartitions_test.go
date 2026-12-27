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

package admission

import (
	"maps"
	"net/http"
	"testing"
)

// addressPartition returns the partition of demo's 192.0.2.10 with ranges.
func addressPartition(ranges ...any) map[string]any {
	return map[string]any{"apiVersion": "dra.voip/v1alpha1", "kind": "AddressPartition",
		"metadata": map[string]any{"name": "demo.192.0.2.10", "finalizers": []any{"dra.voip/address-partition"}},
		"spec":     map[string]any{"realm": "demo", "advertisedIP": "192.0.2.10", "ranges": append([]any{}, ranges...)}}
}

func addressRange(first, last int, record string) map[string]any {
	return map[string]any{"first": first, "last": last, "record": record}
}

func TestAddressPartitionWriters(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin, masters := kubeadmAdmin(e), e.Admin()
	ap := addressPartition(addressRange(20000, 20255, "demo.10.0.0.1"))
	list, path := collection("dra.voip/v1alpha1", "AddressPartition", ""), objectPath(ap)
	const onlyAdmin = "only an administrator creates or updates an AddressPartition"

	untilDenied(t, masters, http.MethodPost, list, ap, onlyAdmin)
	noFinalizer := addressPartition()
	delete(noFinalizer["metadata"].(map[string]any), "finalizers")
	denied(t, admin, http.MethodPost, list, noFinalizer, "an AddressPartition keeps its finalizer")
	allowed(t, admin, http.MethodPost, list, ap)
	denied(t, masters, http.MethodPut, path, getObject(t, admin, path), onlyAdmin)

	// The CRD keeps ranges append-only too; without its rule, the policy
	// still does.
	const appended = "ranges can only be appended, and a range can only become retired"
	dropCRDRule(t, e, "addresspartitions.dra.voip", appended)
	with := func(r map[string]any) map[string]any {
		o := getObject(t, admin, path)
		o["spec"].(map[string]any)["ranges"] = []any{r}
		return o
	}
	untilDenied(t, admin, http.MethodPut, path, with(addressRange(20000, 20255, "demo.10.0.0.2")), "denied request: "+appended)
	for _, r := range [][2]int{{20000, 20251}, {20004, 20255}} {
		denied(t, admin, http.MethodPut, path, with(addressRange(r[0], r[1], "demo.10.0.0.1")), "denied request: "+appended)
	}
	retired := addressRange(20000, 20255, "demo.10.0.0.1")
	retired["retired"] = true
	allowed(t, admin, http.MethodPut, path, with(retired))
	denied(t, admin, http.MethodPut, path, with(addressRange(20000, 20255, "demo.10.0.0.1")), "denied request: "+appended)

	for _, c := range []*client{admin, masters} {
		denied(t, c, http.MethodDelete, path, nil, "no one deletes an AddressPartition")
	}
}

// TestAddressPartitionOneWins sends two writes that give the same ports to
// two records at once, each valid alone: one takes effect.
func TestAddressPartitionOneWins(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	ap := addressPartition()
	list, path := collection("dra.voip/v1alpha1", "AddressPartition", ""), objectPath(ap)
	records := []string{"demo.10.0.0.1", "demo.10.0.0.2"}
	// both sends obj(record) for each record at once and returns the codes.
	both := func(method, path string, obj func(record string) map[string]any) map[int]int {
		type answer struct {
			code int
			body []byte
		}
		ch := make(chan answer)
		var objs []map[string]any
		for _, r := range records {
			objs = append(objs, obj(r))
		}
		for _, o := range objs {
			go func() {
				code, body := admin.Do(t, method, path, o)
				ch <- answer{code, body}
			}()
		}
		codes := map[int]int{}
		for range records {
			a := <-ch
			codes[a.code]++
			t.Logf("%s: %d %.200s", method, a.code, a.body)
		}
		return codes
	}
	want := func(got map[int]int, codes ...int) {
		t.Helper()
		w := map[int]int{}
		for _, c := range codes {
			w[c]++
		}
		if !maps.Equal(got, w) {
			t.Errorf("status codes %v, want %v", got, w)
		}
	}

	want(both(http.MethodPost, list, func(r string) map[string]any {
		return addressPartition(addressRange(20000, 20255, r))
	}), http.StatusCreated, http.StatusConflict)

	add := func(r string) map[string]any {
		o := getObject(t, admin, path)
		s := o["spec"].(map[string]any)
		s["ranges"] = append(s["ranges"].([]any), addressRange(20256, 20511, r))
		return o
	}
	want(both(http.MethodPut, path, add), http.StatusOK, http.StatusConflict)

	// A write of what one read before the other's cannot drop its range or
	// overlap it, also with the present resourceVersion.
	now := getObject(t, admin, path)["spec"].(map[string]any)["ranges"].([]any)
	for msg, ranges := range map[string][]any{
		"ranges can only be appended":           {now[0]},
		"two ranges in effect cannot overlap":   {now[0], now[1], addressRange(20508, 20515, "demo.10.0.0.3")},
		"another record had needs a revocation": {retiredRange(now[0]), now[1], addressRange(20000, 20003, "demo.10.0.0.3")},
	} {
		o := getObject(t, admin, path)
		o["spec"].(map[string]any)["ranges"] = ranges
		denied(t, admin, http.MethodPut, path, o, msg)
	}
	denied(t, admin, http.MethodPut, path, addressPartition(now...), "must be specified for an update")
}

func retiredRange(r any) map[string]any {
	m := maps.Clone(r.(map[string]any))
	m["retired"] = true
	return m
}
