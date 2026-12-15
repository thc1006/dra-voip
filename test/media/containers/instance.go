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

package containers

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// UseInstance makes every podman call of r run in the libpod instance with
// its storage in root and its state in runRoot, whose rootless network
// namespace no other instance shares. pasta's AppArmor profile lets it open
// that namespace's file only under /run/user/<uid>/ or /tmp/, so runRoot
// must be under the former. Empty root and runRoot keep the default
// instance.
func (r *Runtime) UseInstance(root, runRoot string) error {
	if err := CheckInstance(root, runRoot); err != nil {
		return err
	}
	if root == "" && runRoot == "" {
		r.root, r.runRoot = "", ""
		return nil
	}
	if r.Name != "podman" {
		return fmt.Errorf("a libpod instance needs podman, not %s", r.Name)
	}
	r.root, r.runRoot = filepath.Clean(root), filepath.Clean(runRoot)
	return nil
}

// CheckInstance fails unless root and runRoot are paths UseInstance takes.
func CheckInstance(root, runRoot string) error {
	if root == "" && runRoot == "" {
		return nil
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf("podman root %q is not an absolute path", root)
	}
	run := fmt.Sprintf("/run/user/%d/", os.Getuid())
	if !filepath.IsAbs(runRoot) || !strings.HasPrefix(filepath.Clean(runRoot), run) {
		return fmt.Errorf("podman runroot %q is not under %s", runRoot, run)
	}
	return nil
}

// Global returns the flags that select r's libpod instance, if any.
func (r *Runtime) Global() []string {
	if r.root == "" {
		return nil
	}
	return []string{"--root", r.root, "--runroot", r.runRoot}
}

// Argv returns the command line that runs podman with args in r's instance.
func (r *Runtime) Argv(args ...string) []string {
	return slices.Concat([]string{r.Name}, r.Global(), args)
}

// Instance returns the storage and state directories of r's libpod
// instance, or empty strings for the default one.
func (r *Runtime) Instance() (root, runRoot string) { return r.root, r.runRoot }

// Default returns a copy of r that uses the default libpod instance.
func (r *Runtime) Default() *Runtime {
	d := *r
	d.root, d.runRoot = "", ""
	return &d
}

// CommandLine returns the command a person runs for podman args in r's
// instance.
func (r *Runtime) CommandLine(args ...string) string {
	return strings.Join(r.Argv(args...), " ")
}
