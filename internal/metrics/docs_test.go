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

package metrics

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// docs/metrics.md has a row for each metric of the components, and each of
// its rows a metric that a component exports.
func TestDocsListMetrics(t *testing.T) {
	doc, err := os.ReadFile("../../docs/metrics.md")
	if err != nil {
		t.Fatal(err)
	}
	descs := make(chan *prometheus.Desc)
	go func() {
		defer close(descs)
		for _, c := range slices.Concat(Node(), Controller(), Executor()) {
			c.Describe(descs)
		}
	}()
	fqName := regexp.MustCompile(`fqName: "([^"]+)"`)
	exported := map[string]bool{}
	for d := range descs {
		m := fqName.FindStringSubmatch(d.String())
		if m == nil || !strings.Contains(string(doc), "| `"+m[1]+"` |") {
			t.Errorf("%v has no row in docs/metrics.md", d)
			continue
		}
		exported[m[1]] = true
	}
	if len(exported) == 0 {
		t.Error("no metrics described, want at least 1")
	}
	for _, m := range regexp.MustCompile("(?m)^\\| `(dra_voip_[a-z0-9_]+)` \\|").FindAllStringSubmatch(string(doc), -1) {
		if !exported[m[1]] {
			t.Errorf("docs/metrics.md has a row for %s, which no component exports", m[1])
		}
	}
}
