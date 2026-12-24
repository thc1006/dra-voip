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

// Package kubelet reads the kubelet's DRA checkpoint. Its format is the
// kubelet's own, not a stable API, so only the
// checkpoint.dra.kubelet.k8s.io/v1 version is read.
package kubelet

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
)

// CheckpointPath is the kubelet's DRA checkpoint under the default
// --root-dir, seen through the root of PID 1.
const CheckpointPath = "/proc/1/root/var/lib/kubelet/dra_manager_state"

// HasClaim reports whether the DRA checkpoint at path lists claim uid. A
// checkpoint that cannot be read, has a wrong checksum, or has another
// kind or apiVersion is an error.
func HasClaim(path, uid string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var cp struct {
		Data     string
		Checksum uint32
	}
	if err := json.Unmarshal(b, &cp); err != nil {
		return false, fmt.Errorf("kubelet checkpoint %s: %w", path, err)
	}
	if crc32.ChecksumIEEE([]byte(cp.Data)) != cp.Checksum {
		return false, fmt.Errorf("kubelet checkpoint %s: wrong checksum", path)
	}
	var data struct {
		Kind               string `json:"kind"`
		APIVersion         string `json:"apiVersion"`
		ClaimInfoStateList []struct{ ClaimUID string }
	}
	if err := json.Unmarshal([]byte(cp.Data), &data); err != nil {
		return false, fmt.Errorf("kubelet checkpoint %s: %w", path, err)
	}
	if data.Kind != "DRACheckpoint" || data.APIVersion != "checkpoint.dra.kubelet.k8s.io/v1" {
		return false, fmt.Errorf("kubelet checkpoint %s: unknown kind %q or apiVersion %q", path, data.Kind, data.APIVersion)
	}
	for _, c := range data.ClaimInfoStateList {
		if c.ClaimUID == uid {
			return true, nil
		}
	}
	return false, nil
}
