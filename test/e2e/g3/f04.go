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
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	resourceapi "k8s.io/api/resource/v1"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
)

// F04 judges the cooling variant of test/e2e/g3/f04.sh in dir with G1's
// cooling-inbound: the injector's RTP to relay-1's old port is the
// injection, made while relay-1's block cooled.
func F04(dir string) ([]g1.Observation, error) {
	var claim resourceapi.ResourceClaim
	var quarantines v1alpha1.BlockQuarantineList
	for name, v := range map[string]any{"claim-1.json": &claim, "blockquarantines.json": &quarantines} {
		if err := readJSON(filepath.Join(dir, name), v); err != nil {
			return nil, err
		}
	}
	if claim.Status.Allocation == nil || len(claim.Status.Allocation.Devices.Results) != 1 {
		return nil, errors.New("claim-1.json: the claim has not one allocated device")
	}
	r := claim.Status.Allocation.Devices.Results[0]
	c := g1.Cooled{Block: r.Device, Reason: "CoolingInbound", Quarantines: quarantines.Items}
	for name, n := range map[string]*uint64{"counter-before.txt": &c.Before, "counter-after.txt": &c.After} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if _, err := fmt.Sscan(string(b), n); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	out, err := os.ReadFile(filepath.Join(dir, "injector.txt"))
	if err != nil {
		return nil, err
	}
	// The first packet's time is the injection's; a line is "sent SEQ TS UNIXNANO".
	f := strings.Fields(string(out))
	if len(f) < 4 || f[0] != "sent" {
		return nil, errors.New("injector.txt: no packet sent")
	}
	var ns int64
	if _, err := fmt.Sscan(f[3], &ns); err != nil {
		return nil, fmt.Errorf("injector.txt: %w", err)
	}
	c.Sent = time.Unix(0, ns)
	// The pool of a block is its node.
	log, err := os.ReadFile(filepath.Join(dir, "summary", "node-"+r.Pool+".log"))
	if err != nil {
		return nil, err
	}
	if c.Record, err = g1.ReadEvents(bytes.NewReader(log)); err != nil {
		return nil, err
	}
	return []g1.Observation{g1.CoolingInbound(c)}, nil
}
