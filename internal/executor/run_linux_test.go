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
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/controller"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// TestRun sends a request for a record that is not there, then one that
// is answered, then records whose update shows no request to answer, as
// eo-b's would once its witness had the nonce.
func TestRun(t *testing.T) {
	e, ctl, api := applier(t)
	api.eos = []v1alpha1.EndpointOwnership{record("eo-a", 8), record("eo-b", 9)}
	ctx, cancel := context.WithCancel(t.Context())
	records := make(chan controller.Ownership)
	var logs bytes.Buffer
	done := make(chan error)
	go func() { done <- e.Run(ctx, records, slog.New(slog.NewTextHandler(&logs, nil))) }()
	for _, o := range []controller.Ownership{{Name: "eo-c", RequestNonce: nonce}, {Name: "eo-a", RequestNonce: nonce},
		{Name: "eo-b", RequestNonce: nonce, WitnessNonce: nonce}, {Name: "eo-b"}} {
		records <- o
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run: %v, want it canceled", err)
	}
	if api.eos[0].Status.Witness.Nonce != nonce || api.eos[1].Status.Witness.Nonce != "" {
		t.Errorf("witnesses %+v and %+v; want eo-a's alone", api.eos[0].Status.Witness, api.eos[1].Status.Witness)
	}
	if n := strings.Count(strings.Join(ctl.calls, "\n"), "dlg.list"); n != 1 {
		t.Errorf("%d reads of the dialogs, want 1: %q", n, ctl.calls)
	}
	if !strings.Contains(logs.String(), "record=eo-c") {
		t.Errorf("log %q, want eo-c's witness not written", logs.String())
	}
}

func TestRunWatchEnded(t *testing.T) {
	e, _, _ := applier(t)
	records := make(chan controller.Ownership)
	close(records)
	if err := e.Run(t.Context(), records, slog.Default()); err == nil {
		t.Error("Run after the watch ended: no error")
	}
}
