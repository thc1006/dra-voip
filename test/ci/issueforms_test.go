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
	"os"
	"path/filepath"
	"slices"
	"testing"

	"sigs.k8s.io/yaml"
)

// issueForm has every key of GitHub's issue form syntax, so a strict decode
// reports a misspelled one.
type issueForm struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Title       string   `json:"title"`
	Type        string   `json:"type"`
	Labels      []string `json:"labels"`
	Assignees   any      `json:"assignees"`
	Projects    any      `json:"projects"`
	Body        []struct {
		Type       string `json:"type"`
		ID         string `json:"id"`
		Attributes struct {
			Label       string `json:"label"`
			Description string `json:"description"`
			Placeholder string `json:"placeholder"`
			Value       string `json:"value"`
			Render      string `json:"render"`
			Multiple    bool   `json:"multiple"`
			Options     []any  `json:"options"`
			Default     int    `json:"default"`
		} `json:"attributes"`
		Validations struct {
			Required  bool   `json:"required"`
			MinLength int    `json:"min_length"`
			Accept    string `json:"accept"`
		} `json:"validations"`
	} `json:"body"`
}

// TestIssueForms checks the issue forms: GitHub drops a label the repository
// lacks without a word, and leaves out a form it cannot read.
func TestIssueForms(t *testing.T) {
	b, err := os.ReadFile("../../hack/labels.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var file struct{ Labels []struct{ Name string } }
	if err := yaml.Unmarshal(b, &file); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, l := range file.Labels {
		labels = append(labels, l.Name)
	}

	var forms []string
	for _, ext := range []string{"yml", "yaml"} {
		m, err := filepath.Glob("../../.github/ISSUE_TEMPLATE/*." + ext)
		if err != nil {
			t.Fatal(err)
		}
		forms = append(forms, m...)
	}
	for _, path := range forms {
		name := filepath.Base(path)
		if name == "config.yml" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var f issueForm
		if err := yaml.UnmarshalStrict(b, &f); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if f.Name == "" || f.Description == "" || len(f.Body) == 0 {
			t.Errorf("%s: name, description and body are required", name)
		}
		for _, l := range f.Labels {
			if !slices.Contains(labels, l) {
				t.Errorf("%s: label %q is not in hack/labels.yaml", name, l)
			}
		}
		ids := map[string]bool{}
		for i, e := range f.Body {
			if !slices.Contains([]string{"markdown", "input", "textarea", "dropdown", "checkboxes"}, e.Type) {
				t.Errorf("%s: element %d has type %q", name, i, e.Type)
			}
			if e.Type != "markdown" && e.Attributes.Label == "" {
				t.Errorf("%s: element %d (%s) has no label", name, i, e.ID)
			}
			if e.Type == "dropdown" && len(e.Attributes.Options) == 0 {
				t.Errorf("%s: dropdown %s has no options", name, e.ID)
			}
			if e.ID != "" && ids[e.ID] {
				t.Errorf("%s: id %s is used twice", name, e.ID)
			}
			ids[e.ID] = true
		}
	}
	if len(forms) == 0 {
		t.Error("found no issue forms in .github/ISSUE_TEMPLATE")
	}
}
