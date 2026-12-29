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

package g3

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repairRevoked is what the ingress prints of a revocation.
const repairRevoked = `{"Forward":{"First":20016,"Last":20019,"To":""},"Deleted":[],"Left":null}`

// repairKinds are the kinds of N02Repair's observations.
var repairKinds = []string{"n02-repair-steps"}

// n02Run is the files of a run of n02repair.sh.
type n02Run struct {
	files map[string]string
}

// revoked puts what the ingress printed in r's file and worker-b's range.
func (r *n02Run) revoked(did string) {
	r.files["revoked.json"] = did
	r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], fmt.Sprintf("%x", sha256.Sum256([]byte(repairRevoked))),
		fmt.Sprintf("%x", sha256.Sum256([]byte(did))), 1)
}

// writeN02Repair writes the run of a good repair as edit changes it.
func writeN02Repair(t *testing.T, edit func(r *n02Run)) string {
	t.Helper()
	ranges := fmt.Sprintf(`{"first":20016,"last":20019,"record":"ra","retired":true},{"first":20016,"last":20019,"record":"rb","revocationRef":"%x"}`,
		sha256.Sum256([]byte(repairRevoked)))
	r := n02Run{files: map[string]string{
		"revoked.json":     repairRevoked,
		"partitions.json":  `{"kind":"List","items":[{"spec":{"advertisedIP":"10.77.0.11","ranges":[]}},{"spec":{"advertisedIP":"10.77.0.9","ranges":[` + ranges + `]}}]}`,
		"records-end.json": `{"kind":"List","items":[{"metadata":{"name":"ra"},"spec":{"owners":[{"nodeName":"worker-b"},{"nodeName":"worker-a"}]}},{"metadata":{"name":"rb"},"spec":{"owners":[{"nodeName":"worker-b"}]}}]}`,
	}}
	if edit != nil {
		edit(&r)
	}
	dir := t.TempDir()
	for name, s := range r.files {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// repairIs judges dir and wants an observation of each of repairKinds,
// and only those of want to not pass, each with its result and the text in
// its reasons.
func repairIs(t *testing.T, dir string, want map[string][2]string) {
	t.Helper()
	obs, err := N02Repair(dir)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range obs {
		kinds = append(kinds, o.Kind)
		w, ok := want[o.Kind]
		if !ok {
			w = [2]string{"holds", ""}
		}
		if got := fmt.Sprint(o.Reasons); string(o.Result) != w[0] || !strings.Contains(got, w[1]) {
			t.Errorf("%s = %s %s, want %s with %q", o.Kind, o.Result, got, w[0], w[1])
		}
	}
	if !slices.Equal(kinds, repairKinds) {
		t.Errorf("observations of %q, want %q", kinds, repairKinds)
	}
}

func TestN02Repair(t *testing.T) {
	const steps = "n02-repair-steps"
	cut := func(files map[string]string, name string) { files[name] = files[name][:len(files[name])-9] }
	for name, tc := range map[string]struct {
		edit func(r *n02Run)
		want map[string][2]string
	}{
		"good": {nil, nil},
		"a step did not succeed": {func(r *n02Run) { r.files["stopped-at"] = "retire\n" },
			map[string][2]string{steps: {"fail", "stopped at retire"}}},
		"a step did not succeed, and no records": {func(r *n02Run) {
			r.files["stopped-at"] = "retire\n"
			delete(r.files, "partitions.json")
		}, map[string][2]string{steps: {"fail", "stopped at retire"}}},
		"stopped-at is empty": {func(r *n02Run) { r.files["stopped-at"] = "" }, map[string][2]string{steps: {"void", "stopped-at"}}},
		"worker-a's range is in effect": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `,"retired":true`, "", 1)
			delete(r.files, "revoked.json")
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b has another range": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"first":20016,"last":20019,"record":"rb"`, `"first":20020,"last":20023,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b's range is retired": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"record":"rb"`, `"record":"rb","retired":true`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b's range starts later": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"first":20016,"last":20019,"record":"rb"`, `"first":20018,"last":20019,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"no partition":       {func(r *n02Run) { r.files["partitions.json"] = `{"kind":"List","items":[]}` }, map[string][2]string{steps: {"fail", "no AddressPartition"}}},
		"another revocation": {func(r *n02Run) { r.files["revoked.json"] = repairRevoked + "\n" }, map[string][2]string{steps: {"fail", "revocationRef"}}},
		"no revocationRef, and no revoked.json": {func(r *n02Run) {
			p, _, _ := strings.Cut(r.files["partitions.json"], `,"revocationRef"`)
			r.files["partitions.json"] = p + "}]}}]}"
			delete(r.files, "revoked.json")
		}, map[string][2]string{steps: {"fail", "no revocationRef"}}},
		"worker-b's range ends earlier": {func(r *n02Run) {
			r.files["partitions.json"] = strings.Replace(r.files["partitions.json"], `"last":20019,"record":"rb"`, `"last":20018,"record":"rb"`, 1)
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-a has two ranges": {func(r *n02Run) {
			r.files["partitions.json"] = strings.TrimSuffix(r.files["partitions.json"], "]}}]}") + `,{"first":20024,"last":20027,"record":"ra"}]}}]}`
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"worker-b has two ranges": {func(r *n02Run) {
			r.files["partitions.json"] = strings.TrimSuffix(r.files["partitions.json"], "]}}]}") + `,{"first":20024,"last":20027,"record":"rb"}]}}]}`
		}, map[string][2]string{steps: {"fail", "not one, retired and in effect"}}},
		"the ingress still forwards": {func(r *n02Run) {
			r.revoked(strings.Replace(repairRevoked, `"To":""`, `"To":"10.77.0.11"`, 1))
		}, map[string][2]string{steps: {"void", "not the range"}}},
		"the ingress revoked another range": {func(r *n02Run) { r.revoked(strings.Replace(repairRevoked, "20019", "20018", 1)) },
			map[string][2]string{steps: {"void", "not the range"}}},
		"a flow is left": {func(r *n02Run) { r.revoked(strings.Replace(repairRevoked, "null", "[{}]", 1)) },
			map[string][2]string{steps: {"void", "no flow left"}}},
		"partitions are a Status": {func(r *n02Run) { r.files["partitions.json"] = `{"kind":"Status"}` }, map[string][2]string{steps: {"void", "partitions.json"}}},
		"records are {}":          {func(r *n02Run) { r.files["records-end.json"] = `{}` }, map[string][2]string{steps: {"void", "records-end.json"}}},
		"no revoked.json":         {func(r *n02Run) { delete(r.files, "revoked.json") }, map[string][2]string{steps: {"void", "revoked.json"}}},
		"revoked.json is cut":     {func(r *n02Run) { cut(r.files, "revoked.json") }, map[string][2]string{steps: {"void", "revoked.json"}}},
		"partitions are cut":      {func(r *n02Run) { cut(r.files, "partitions.json") }, map[string][2]string{steps: {"void", "partitions.json"}}},
		"records are empty":       {func(r *n02Run) { r.files["records-end.json"] = "" }, map[string][2]string{steps: {"void", "records-end.json"}}},
	} {
		t.Run(name, func(t *testing.T) { repairIs(t, writeN02Repair(t, tc.edit), tc.want) })
	}
}
