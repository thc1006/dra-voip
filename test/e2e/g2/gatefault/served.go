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

package gatefault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// journalSize is the size a relay gives its journal when it makes it.
var journalSize int64 = journal.Size

// served is a relay of the run: its RelayEpoch, block and journal.
type served struct {
	epoch   v1alpha1.RelayEpochSpec
	block   v1alpha1.BlockEntry
	journal []journal.Record
	whole   bool // journal has every record
}

// readServed reads the run's relays from the inventory and record/g2. An
// error says what is missing or cut; the rest is returned, with the blocks
// of the inventory.
func readServed(dir string) ([]served, []v1alpha1.BlockEntry, error) {
	var eos v1alpha1.EndpointOwnershipList
	var res v1alpha1.RelayEpochList
	record := filepath.Join(dir, "record", "g2")
	errs := []error{g2.ReadJSON(dir, "endpointownerships.json", &eos), g2.ReadJSON(record, "relayepochs.json", &res)}
	unnamed, _ := filepath.Glob(filepath.Join(record, "journal-*.ng.journal"))
	var blocks []v1alpha1.BlockEntry
	for _, eo := range eos.Items {
		blocks = append(blocks, eo.Spec.Blocks...)
	}
	var out []served
	for _, re := range res.Items {
		file := filepath.Join(record, fmt.Sprintf("journal-%s-%s.ng.journal", re.Spec.Node, re.Spec.ClaimUID))
		unnamed = slices.DeleteFunc(unnamed, func(f string) bool { return f == file })
		block, err := g2.BlockOf(eos.Items, re)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rs, err := journal.Records(file)
		if fi, serr := os.Stat(file); err == nil && serr == nil && fi.Size() != journalSize {
			err = fmt.Errorf("%d bytes, want %d", fi.Size(), journalSize)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", file, err))
		}
		out = append(out, served{re.Spec, block, rs, err == nil})
	}
	for _, f := range unnamed {
		errs = append(errs, fmt.Errorf("relayepochs.json has no RelayEpoch of %s", f))
	}
	return out, blocks, errors.Join(errs...)
}
