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

package kubelet

import (
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kubeletCheckpoint is the checkpoint of one claim in kubelet v1.37.4's
// pkg/kubelet/cm/dra/state/checkpointer_test.go.
const kubeletCheckpoint = `{"Data":"{\"kind\":\"DRACheckpoint\",\"apiVersion\":\"checkpoint.dra.kubelet.k8s.io/v1\",\"ClaimInfoStateList\":[{\"ClaimUID\":\"067798be-454e-4be4-9047-1aa06aea63f7\",\"ClaimName\":\"example\",\"Namespace\":\"default\",\"PodUIDs\":{\"139cdb46-f989-4f17-9561-ca10cfb509a6\":{}},\"DriverState\":{\"test-driver.cdi.k8s.io\":{\"Devices\":[{\"PoolName\":\"worker-1\",\"DeviceName\":\"dev-1\",\"ShareID\":null,\"RequestNames\":[\"test request\"],\"CDIDeviceIDs\":[\"example.com/example=cdi-example\"]}]}}}]}","Checksum":2570581864}`

const listed = "067798be-454e-4be4-9047-1aa06aea63f7"

// checkpoint returns a checkpoint of data with its checksum.
func checkpoint(t *testing.T, data string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"Data": data, "Checksum": crc32.ChecksumIEEE([]byte(data))})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHasClaim(t *testing.T) {
	for _, c := range []struct {
		name, file, uid string
		want            bool
		wantErr         string
	}{
		{name: "listed", file: kubeletCheckpoint, uid: listed, want: true},
		{name: "not listed", file: kubeletCheckpoint, uid: "other"},
		{name: "listed second", file: checkpoint(t, `{"kind":"DRACheckpoint","apiVersion":"checkpoint.dra.kubelet.k8s.io/v1","ClaimInfoStateList":[{"ClaimUID":"other"},{"ClaimUID":"`+listed+`"}]}`),
			uid: listed, want: true},
		// What the kubelet writes when it starts without a checkpoint.
		{name: "empty", file: checkpoint(t, `{"kind":"DRACheckpoint","apiVersion":"checkpoint.dra.kubelet.k8s.io/v1","ClaimInfoStateList":null}`), uid: listed},
		{name: "wrong checksum", file: strings.Replace(kubeletCheckpoint, "2570581864", "2570581865", 1), uid: listed, wantErr: "wrong checksum"},
		{name: "other version", file: checkpoint(t, `{"kind":"DRACheckpoint","apiVersion":"checkpoint.dra.kubelet.k8s.io/v2","ClaimInfoStateList":[{"ClaimUID":"`+listed+`"}]}`),
			uid: listed, wantErr: `apiVersion "checkpoint.dra.kubelet.k8s.io/v2"`},
		{name: "other kind", file: checkpoint(t, `{"kind":"Other","apiVersion":"checkpoint.dra.kubelet.k8s.io/v1","ClaimInfoStateList":[{"ClaimUID":"`+listed+`"}]}`),
			uid: listed, wantErr: `unknown kind "Other"`},
		{name: "no kind", file: checkpoint(t, `{"ClaimInfoStateList":[{"ClaimUID":"`+listed+`"}]}`), uid: listed, wantErr: `unknown kind ""`},
		{name: "not JSON", file: "{", uid: listed, wantErr: "unexpected end of JSON input"},
		{name: "data not JSON", file: checkpoint(t, "{"), uid: listed, wantErr: "dra_manager_state: unexpected end of JSON input"},
		{name: "missing", uid: listed, wantErr: "no such file"},
	} {
		path := filepath.Join(t.TempDir(), "dra_manager_state")
		if c.file != "" {
			if err := os.WriteFile(path, []byte(c.file), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := HasClaim(path, c.uid)
		if got != c.want || (err == nil) != (c.wantErr == "") || err != nil && !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("%s: HasClaim = %t, %v; want %t, error with %q", c.name, got, err, c.want, c.wantErr)
		}
	}
}
