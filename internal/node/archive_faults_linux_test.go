//go:build dravoip_faults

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

package node

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/internal/fault"
	"github.com/thc1006/dra-voip/internal/state"
)

// A start that stops at any step of the corruption path leaves the next
// start to finish it and send the Event naming the archive.
func TestRunArchiveStopped(t *testing.T) {
	for _, point := range []string{fault.CorruptAfterNewDB, fault.CorruptAfterSwap, fault.CorruptAfterArchiveRename} {
		t.Run(point, func(t *testing.T) {
			old := fault.Dir
			fault.Dir = t.TempDir()
			defer func() { fault.Dir = old }()
			err := os.WriteFile(filepath.Join(fault.Dir, "faults.json"), []byte(`[{"point":"`+point+`","action":"error","count":1,"errno":5}]`), 0o600)
			if err != nil {
				t.Fatal(err)
			}
			tn := newTestNode(t)
			tn.api.eo.Name = ""
			dir := t.TempDir()
			corrupt := bytes.Repeat([]byte("x"), 9000)
			if err := os.WriteFile(filepath.Join(dir, state.DBName), corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			r := startRunIn(t, tn, dir)
			if err := <-r.done; err == nil {
				t.Fatal("first start: no error")
			}
			r.done <- nil
			r = startRunIn(t, tn, dir)
			r.devices(t, 0)
			arch, _ := filepath.Glob(filepath.Join(dir, "archive", "*", state.DBName))
			if len(arch) != 1 {
				t.Fatalf("archived files %q, want one", arch)
			}
			if b, _ := os.ReadFile(arch[0]); !bytes.Equal(b, corrupt) {
				t.Errorf("%s holds %d bytes, want the %d of the corrupt file", arch[0], len(b), len(corrupt))
			}
			evs, err := r.kube.CoreV1().Events(metav1.NamespaceDefault).List(t.Context(), metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(evs.Items) != 1 || evs.Items[0].Reason != "StateArchived" || !strings.Contains(evs.Items[0].Message, filepath.Dir(arch[0])) {
				t.Errorf("Events %+v after the next start, want one StateArchived naming %s", evs.Items, filepath.Dir(arch[0]))
			}
		})
	}
}
