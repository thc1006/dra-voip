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

package ci

import (
	"strings"
	"testing"
)

// TestKeptImagesBeforeBuilds checks that g1-kind takes the images and Helm
// the host keeps before its builds, and that each build skips what was taken.
func TestKeptImagesBeforeBuilds(t *testing.T) {
	steps := load(t, "e2e-kind.yml").Jobs["g1-kind"].Steps
	step := func(run string) int {
		for i, s := range steps {
			if strings.Contains(s.Run, run) {
				return i
			}
		}
		t.Fatalf("g1-kind has no step that runs %s", run)
		return 0
	}
	take := step("hack/kind/kept-images.sh take")
	for _, want := range []string{
		"if [[ -n ${DRAVOIP_KIND_IMAGES:-} ]]; then",
		`echo "KIND_NODE_IMAGE_RECORD=$DRAVOIP_KIND_IMAGES/kind-node/node-image.json" >>"$GITHUB_ENV"`,
		`echo "DRAVOIP_HELM=$DRAVOIP_KIND_IMAGES/helm" >>"$GITHUB_ENV"`,
	} {
		if !strings.Contains(steps[take].Run, want) {
			t.Errorf("g1-kind's take step lacks %q: %q", want, steps[take].Run)
		}
	}
	for _, tc := range []struct{ run, skip string }{
		{run: "hack/kind/build-node-image.sh", skip: "!contains(steps.kept.outputs.took, 'kind-node')"},
		{run: "hack/build-images.sh", skip: `!= *" rtpengine "*`},
	} {
		s := steps[step(tc.run)]
		if step(tc.run) < take || !strings.Contains(s.If+"\n"+s.Run, tc.skip) {
			t.Errorf("g1-kind runs %s before the take or without %q: if %q, run %q", tc.run, tc.skip, s.If, s.Run)
		}
	}
}
