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

package kube

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRESTConfigExplicitPath(t *testing.T) {
	dir := t.TempDir()
	write := func(name, host string) string {
		p := filepath.Join(dir, name)
		cfg := "apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: " + host +
			"\ncontexts:\n- name: c\n  context:\n    cluster: c\n    user: u\ncurrent-context: c\nusers:\n- name: u\n  user: {}\n"
		if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Setenv("KUBECONFIG", write("env", "https://192.0.2.2:6443"))
	cfg, err := RESTConfig(write("explicit", "https://192.0.2.1:6443"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://192.0.2.1:6443" {
		t.Errorf("host %q, want the explicit file's https://192.0.2.1:6443", cfg.Host)
	}
}

func TestParseManagedNamespaces(t *testing.T) {
	for _, c := range []struct {
		list string
		want []string
		err  string
	}{
		{"", nil, ""},
		{"voip-a,voip-b", []string{"voip-a", "voip-b"}, ""},
		{"voip-a,", nil, "has an empty namespace"},
		{"Voip_a", nil, `"Voip_a" is not a namespace name`},
		// A subdomain, not a label.
		{"voip.a", nil, "must not contain dots"},
		{strings.Repeat("a", 64), nil, "no more than 63 characters"},
		{"voip-a,voip-b,voip-a", nil, "lists voip-a twice"},
	} {
		got, err := ParseManagedNamespaces(c.list)
		if !slices.Equal(got, c.want) || (err == nil) != (c.err == "") || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("ParseManagedNamespaces(%q) = %q, %v; want %q and an error with %q", c.list, got, err, c.want, c.err)
		}
	}
}
