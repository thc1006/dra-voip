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

package g2

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/test/media/capture/pcaptest"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// The judges built on Path report what it could not read.
func TestPathVoidKept(t *testing.T) {
	r, transferred := passing(), passingTransfer()
	r.journal, transferred.path.journal = nil, nil
	fail, void := Refreshed(r.write(t))
	if fail != nil || !says(void, "ng.journal") {
		t.Errorf("Refreshed() = %v, %v; want ng.journal in void alone", fail, void)
	}
	if err := Transfer(transferred.write(t)); !says(err, "ng.journal") {
		t.Errorf("Transfer() = %v, want ng.journal", err)
	}
}

// Refreshed fails a call whose capture shows a refused refresh.
func TestRefreshedRefusal(t *testing.T) {
	formal, err := os.ReadFile("../../media/runjson/testdata/lab-formal.json")
	if err != nil {
		t.Fatal(err)
	}
	dir, us := passing().write(t), refreshed()
	edit(us[23:24], "200 OK", "488 Not Acceptable Here")
	call := writeFiles(t, map[string]any{"call/topology.json": topology.G0b(), "call/run.json": string(formal), "call/capture/bridge.pcap": ""})
	pcaptest.WriteUDP(t, filepath.Join(call, "call/capture/bridge.pcap"), us)
	if err := os.CopyFS(dir, os.DirFS(call)); err != nil {
		t.Fatal(err)
	}
	if fail, _ := Refreshed(dir); !says(fail, "488") {
		t.Errorf("Refreshed() fails for %v, want the 488 to an UPDATE", fail)
	}
}
