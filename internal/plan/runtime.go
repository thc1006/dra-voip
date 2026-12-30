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

package plan

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/internal/files"
)

// ContainerdConfig is what preflight needs of containerd config dump.
type ContainerdConfig struct {
	EnableCDI     bool
	CDISpecDirs   []string
	SystemdCgroup bool // of the runtime runc
}

// parseContainerd reads the CDI settings and runc's SystemdCgroup off the
// output of containerd config dump, line by line.
func parseContainerd(dump string) ContainerdConfig {
	var c ContainerdConfig
	runc := false // in the table of runc's options
	for line := range strings.Lines(dump) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			runc = strings.HasSuffix(line, ".containerd.runtimes.runc.options]")
			continue
		}
		k, v, _ := strings.Cut(line, "=")
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "enable_cdi":
			c.EnableCDI = v == "true"
		case "SystemdCgroup":
			if runc {
				c.SystemdCgroup = v == "true"
			}
		case "cdi_spec_dirs":
			for d := range strings.SplitSeq(strings.Trim(v, "[]"), ",") {
				if d = strings.Trim(strings.TrimSpace(d), `'"`); d != "" {
					c.CDISpecDirs = append(c.CDISpecDirs, d)
				}
			}
		}
	}
	return c
}

// kubeletVerbosity returns logging.verbosity in the last "Effective
// KubeletConfiguration" of a kubelet log, or "" without one.
func kubeletVerbosity(log string) string {
	i := strings.LastIndex(log, `"Effective KubeletConfiguration"`)
	if i < 0 {
		return ""
	}
	for line := range strings.Lines(log[i:]) {
		l := strings.TrimSpace(line)
		if l == ">" {
			break
		}
		if v, ok := strings.CutPrefix(l, "verbosity:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// checkRuntime checks containerd's CDI settings and that runc uses systemd
// for cgroups, our CDI specs outside files.CDIDir, the kubelet's log
// verbosity on a worker and the node's nft table. A probe that could not run
// fails its item.
func checkRuntime(r *Report, node string, f HostFacts, worker bool) {
	check := func(item string, err error) {
		if e := errOf(f.Errs[item]); e != nil {
			err = e
		}
		r.add(item, node, err)
	}
	c := f.Containerd
	var err error
	switch {
	case !c.EnableCDI:
		err = errors.New("enable_cdi is not true")
	case !slices.Contains(c.CDISpecDirs, files.CDIDir):
		err = fmt.Errorf("cdi_spec_dirs %q has no %s", c.CDISpecDirs, files.CDIDir)
	}
	check("containerd-cdi", err)
	err = nil
	if !c.SystemdCgroup {
		err = errors.New("SystemdCgroup of containerd's runtime runc is not true")
	}
	check("systemd-cgroup", err)
	err = nil
	if len(f.OurSpecs) > 0 {
		err = fmt.Errorf("specs of kind %s outside %s: %s", files.CDIKind, files.CDIDir, strings.Join(f.OurSpecs, ", "))
	}
	check("cdi-other-dirs", err)
	if worker {
		err = nil
		if f.KubeletVerbosity != "4" {
			err = fmt.Errorf("kubelet logging.verbosity is %q, not 4", f.KubeletVerbosity)
		}
		check("kubelet-verbosity", err)
	}
	check("nft", nil)
}
