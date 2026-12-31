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

package m04

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// A new call that failed fails the run though the call before it is missing.
func TestJudgeNewCallMissing(t *testing.T) {
	t.Parallel()
	dir := fullRun(t)
	if err := os.Rename(filepath.Join(dir, "call-n1"), filepath.Join(dir, "call-n2")); err != nil {
		t.Fatal(err)
	}
	leaked("call-n2", CallN.Callee, g0a.ToneAmplitude/8)(t, dir)
	const want = "m04-new-call: call-n2: ua-d does not hear ua-c: own tone"
	if result, reasons := Judge(dir); result != Fail || len(reasons) != 1 || !strings.HasPrefix(reasons[0], want) {
		t.Errorf("Judge() = %s, %q; want %s with %q", result, reasons, Fail, want)
	}
}
