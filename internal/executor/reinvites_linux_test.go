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
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/thc1006/dra-voip/internal/metrics"
)

// The re-INVITE failures are the sums over the sets of resf and resu, as
// Kamailio has them: they start again with it, and stay while its ctl does
// not answer.
func TestCountReinvites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e, ctl, _ := applier(t)
		want := func(when, failed, unknown string) {
			t.Helper()
			time.Sleep(reinviteEvery)
			_ = e.reconcile(t.Context())
			text := `# HELP dra_voip_executor_reinvite_failures_total Failures since Kamailio started that may have left a call's media on an offer that its dialog does not have, by result.
# TYPE dra_voip_executor_reinvite_failures_total counter
dra_voip_executor_reinvite_failures_total{result="failed"} ` + failed + `
dra_voip_executor_reinvite_failures_total{result="unknown"} ` + unknown + "\n"
			if err := testutil.CollectAndCompare(metrics.ReinviteFailures, strings.NewReader(text)); err != nil {
				t.Errorf("%s: %v", when, err)
			}
		}
		want("without a failure", "0", "0")
		ctl.tables["resf"] = map[string]string{"7": "2", "8": "1"}
		ctl.tables["resu"] = map[string]string{"8": "4"}
		want("after failures of two sets", "3", "4")
		ctl.fail["htable.get"] = errors.New("ctl: connection refused")
		ctl.calls = nil
		want("while Kamailio is down", "3", "4")
		if s := strings.Join(ctl.calls, "\n"); strings.Contains(s, "htable.dump res") {
			t.Errorf("calls while Kamailio is down: %q, want no read of the counts", ctl.calls)
		}
		clear(ctl.fail)
		clear(ctl.tables["resf"])
		clear(ctl.tables["resu"])
		want("after a restart of Kamailio", "0", "0")
	})
}
