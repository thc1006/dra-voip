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
)

// CDIDir is the CDI directory where dra-voip-node writes its specs.
const CDIDir = "/var/run/cdi"

// CDIKind is the kind of dra-voip-node's CDI specs.
const CDIKind = "dra.voip/endpoint"

// ContainerdConfig is what preflight needs of containerd config dump.
type ContainerdConfig struct {
	EnableCDI, SystemdCgroup bool
	CDISpecDirs              []string
}

// parseContainerd reads the CDI settings and runc's SystemdCgroup off the
// output of containerd config dump, line by line.
func parseContainerd(dump string) ContainerdConfig {
	var c ContainerdConfig
	section := ""
	for line := range strings.Lines(dump) {
		l := strings.TrimSpace(line)
		if strings.HasPrefix(l, "[") {
			section = l
			continue
		}
		k, v, _ := strings.Cut(l, "=")
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); {
		case k == "enable_cdi":
			c.EnableCDI = v == "true"
		case k == "cdi_spec_dirs":
			for d := range strings.SplitSeq(strings.Trim(v, "[]"), ",") {
				if d = strings.Trim(strings.TrimSpace(d), `'"`); d != "" {
					c.CDISpecDirs = append(c.CDISpecDirs, d)
				}
			}
		case k == "SystemdCgroup" && strings.HasSuffix(section, ".runtimes.runc.options]"):
			c.SystemdCgroup = v == "true"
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

// checkRuntime checks containerd's CDI and cgroup settings, our CDI specs
// outside CDIDir, the kubelet's log verbosity on a worker and the node's
// nft table. A probe that could not run fails its item.
func checkRuntime(r *Report, node string, f HostFacts, worker bool) {
	check := func(item string, err error) {
		if e := f.Errs[item]; e != "" {
			err = errors.New(e)
		}
		r.add(item, node, err)
	}
	c := f.Containerd
	var err error
	switch {
	case !c.EnableCDI:
		err = errors.New("enable_cdi is not true")
	case !slices.Contains(c.CDISpecDirs, CDIDir):
		err = fmt.Errorf("cdi_spec_dirs %q has no %s", c.CDISpecDirs, CDIDir)
	}
	check("containerd-cdi", err)
	err = nil
	if !c.SystemdCgroup {
		err = errors.New("runc's SystemdCgroup is not true")
	}
	check("systemd-cgroup", err)
	err = nil
	if len(f.OurSpecs) > 0 {
		err = fmt.Errorf("specs of kind %s outside %s: %s", CDIKind, CDIDir, strings.Join(f.OurSpecs, ", "))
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
