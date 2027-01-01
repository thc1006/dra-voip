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

package chart

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// The chart's g2.cfg is the one the Kamailio tests run.
func TestKamailioCfg(t *testing.T) {
	b, err := os.ReadFile("files/g2.cfg")
	if err != nil || !bytes.Equal(b, kamailio.G2) {
		t.Errorf("files/g2.cfg differs from config/kamailio/g2.cfg (%v): cp config/kamailio/g2.cfg deployments/helm/dra-voip/files/", err)
	}
	var cm corev1.ConfigMap
	objs := mustRender(t)
	if ns := get(t, objs, "ConfigMap", "kamailio-cfg", &cm); ns != "kamailio" || cm.Data["g2.cfg"]+"\n" != string(kamailio.G2) ||
		cm.Data["ua.list"] != "1 192.0.2.0 24 0\n" {
		t.Errorf("ConfigMap kamailio-cfg in %q with ua.list %q and g2.cfg equal %v", ns, cm.Data["ua.list"], cm.Data["g2.cfg"]+"\n" == string(kamailio.G2))
	}
}

// Kamailio reads g2.cfg through a subPath mount, which an update of the
// ConfigMap does not reach, so the Pod template changes with the file. It
// does not change with the UA list, which the executor has Kamailio load.
func TestKamailioCfgChecksum(t *testing.T) {
	var d, other appsv1.Deployment
	get(t, mustRender(t), "Deployment", "kamailio", &d)
	want := fmt.Sprintf("%x", sha256.Sum256(kamailio.G2))
	if got := d.Spec.Template.Annotations["dra.voip/g2-cfg"]; got != want {
		t.Errorf("annotation dra.voip/g2-cfg %q, want the SHA-256 of g2.cfg, %s", got, want)
	}
	get(t, mustRender(t, "--set", "kamailio.uaList=1 198.51.100.7 32 0"), "Deployment", "kamailio", &other)
	if !reflect.DeepEqual(d, other) {
		t.Errorf("another kamailio.uaList changes the Deployment:\n%+v\nwant\n%+v", other, d)
	}
}

func TestKamailioPod(t *testing.T) {
	var d appsv1.Deployment
	if ns := get(t, mustRender(t), "Deployment", "kamailio", &d); ns != "kamailio" {
		t.Errorf("Deployment in %q, want kamailio", ns)
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 1 || d.Spec.Strategy.Type != appsv1.RecreateDeploymentStrategyType {
		t.Errorf("replicas %v, strategy %+v, want 1 and Recreate", d.Spec.Replicas, d.Spec.Strategy)
	}
	p := d.Spec.Template.Spec
	if p.ServiceAccountName != "voip-kamailio-executor" || p.AutomountServiceAccountToken == nil || *p.AutomountServiceAccountToken ||
		!p.HostNetwork || p.NodeSelector["node-role.kubernetes.io/control-plane"] != "" || len(p.NodeSelector) != 1 {
		t.Errorf("serviceAccountName %q, automount %v, hostNetwork %v, nodeSelector %v; want the executor's, no automount, "+
			"the host network of a control plane node", p.ServiceAccountName, p.AutomountServiceAccountToken, p.HostNetwork, p.NodeSelector)
	}
	// The namespace is exempt from Pod Security Admission. A group set for
	// the Pod would be every container's.
	if s := p.SecurityContext; s == nil || s.SeccompProfile == nil || s.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault ||
		s.RunAsGroup != nil || s.FSGroup != nil || len(s.SupplementalGroups) != 0 {
		t.Errorf("Pod securityContext %+v, want seccompProfile RuntimeDefault and no groups", s)
	}
	byName := map[string]corev1.Container{}
	var names []string
	// runAsUser is explicit and not the relays' 10001; 70 is postgres in
	// the PostgreSQL image. Group 10002 opens the ctl socket.
	users := map[string][2]int64{"state": {0, 10002}, "schema": {65534, 65534}, "database": {70, 70}, "postgres": {70, 70},
		"kamailio": {10002, 10002}, "executor": {10003, 10002}}
	for _, c := range append(slices.Clone(p.InitContainers), p.Containers...) {
		byName[c.Name], names = c, append(names, c.Name)
		s := c.SecurityContext
		if s == nil || s.RunAsUser == nil || s.RunAsGroup == nil || [2]int64{*s.RunAsUser, *s.RunAsGroup} != users[c.Name] {
			t.Fatalf("container %s: securityContext %+v, want runAsUser and runAsGroup %d", c.Name, s, users[c.Name])
		}
		if (c.Name == "kamailio" || c.Name == "executor") && (s.RunAsNonRoot == nil || !*s.RunAsNonRoot) {
			t.Errorf("%s: runAsNonRoot %v, want true", c.Name, s.RunAsNonRoot)
		}
		if s.AllowPrivilegeEscalation == nil || *s.AllowPrivilegeEscalation || s.ReadOnlyRootFilesystem == nil || !*s.ReadOnlyRootFilesystem ||
			s.Capabilities == nil || !slices.Equal(s.Capabilities.Drop, []corev1.Capability{"ALL"}) || len(s.Capabilities.Add) != 0 {
			t.Errorf("container %s: securityContext %+v, want no privilege escalation, a read-only root and all capabilities dropped", c.Name, s)
		}
	}
	if !slices.Equal(names, []string{"state", "schema", "database", "postgres", "kamailio", "executor"}) {
		t.Fatalf("containers %q, want state, schema and database, then postgres, kamailio and executor", names)
	}
	// Requests keep the Pod out of BestEffort.
	for _, c := range p.Containers {
		if r := c.Resources.Requests; r.Cpu().IsZero() || r.Memory().IsZero() {
			t.Errorf("container %s: requests %v, want CPU and memory", c.Name, r)
		}
	}
	k, e := byName["kamailio"], byName["executor"]
	if !slices.Equal(k.Args, []string{"-f", "/cfg/g2.cfg", "-M", "16", "-m", "512", "-l", "udp:192.0.2.1:5060", "-A", "WITH_STRICT_SOURCE", "-A", "WITH_PORT_LATCHING"}) || k.Image != "ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4" {
		t.Errorf("kamailio: image %s, args %q", k.Image, k.Args)
	}
	want := []string{"--control-term=kamailio-0", "--ctl=/run/kamailio/kamailio_ctl", "--database=postgres://kamailio@/kamailio?host=/run/postgresql",
		"--dir=/var/lib/dra-voip-executor", "--ready=/run/dra-voip-ready/ctl", "--ua-list=/etc/kamailio/dra-voip/ua.list"}
	if e.Image != executorImage || !slices.Equal(e.Args, want) {
		t.Errorf("executor: image %s, args %q, want %s, %q", e.Image, e.Args, executorImage, want)
	}
	// The ctl socket's volume is Kamailio's and the executor's alone, and
	// only the executor has a token.
	mounts := map[string][]string{}
	for _, name := range names {
		for _, m := range byName[name].VolumeMounts {
			mounts[m.Name] = append(mounts[m.Name], name+":"+m.MountPath)
		}
	}
	if got := mounts["ctl"]; !slices.Equal(got, []string{"kamailio:/run/kamailio", "executor:/run/kamailio"}) {
		t.Errorf("ctl mounted at %q, want /run/kamailio in kamailio and executor", got)
	}
	if got := mounts["ready"]; !slices.Equal(got, []string{"kamailio:/run/dra-voip-ready", "executor:/run/dra-voip-ready"}) {
		t.Errorf("ready mounted at %q, want /run/dra-voip-ready in kamailio and executor", got)
	}
	// Only the executor writes the mark.
	for _, name := range []string{"kamailio", "executor"} {
		for _, m := range byName[name].VolumeMounts {
			if m.Name == "ready" && m.ReadOnly != (name == "kamailio") {
				t.Errorf("%s: ready mount readOnly %v, want %v", name, m.ReadOnly, name == "kamailio")
			}
		}
	}
	if got := mounts["token"]; !slices.Equal(got, []string{"executor:/var/run/secrets/kubernetes.io/serviceaccount"}) {
		t.Errorf("token mounted at %q, want the executor's only", got)
	}
	vol := func(name string) *corev1.Volume {
		if i := slices.IndexFunc(p.Volumes, func(v corev1.Volume) bool { return v.Name == name }); i >= 0 {
			return &p.Volumes[i]
		}
		return nil
	}
	// Whole, not by subPath, which would hide a change of the list.
	for _, name := range []string{"kamailio", "executor"} {
		if !slices.ContainsFunc(byName[name].VolumeMounts, func(m corev1.VolumeMount) bool {
			return m.Name == "ualist" && m.MountPath == "/etc/kamailio/dra-voip" && m.SubPath == "" && m.ReadOnly
		}) {
			t.Errorf("%s: mounts %+v, want ualist read-only at /etc/kamailio/dra-voip", name, byName[name].VolumeMounts)
		}
	}
	if v := vol("ualist"); v == nil || v.ConfigMap == nil || v.ConfigMap.Name != "kamailio-cfg" ||
		!slices.Equal(v.ConfigMap.Items, []corev1.KeyToPath{{Key: "ua.list", Path: "ua.list"}}) {
		t.Errorf("volume ualist %+v, want ua.list of kamailio-cfg", v)
	}
	if v := vol("state"); v == nil || v.HostPath == nil || v.HostPath.Path != "/var/lib/dra-voip-executor" {
		t.Errorf("volume state %+v, want the host's /var/lib/dra-voip-executor", v)
	}
	// The mark is written each second; memory spares the disk.
	if v := vol("ready"); v == nil || v.EmptyDir == nil || v.EmptyDir.Medium != corev1.StorageMediumMemory {
		t.Errorf("volume ready %+v, want an emptyDir in memory", v)
	}
	if got := mounts["state"]; !slices.Equal(got, []string{"state:/var/lib/dra-voip-executor", "executor:/var/lib/dra-voip-executor"}) {
		t.Errorf("state mounted at %q, want the init container's and the executor's only", got)
	}
	// The executor's group gets the directory once no executor has the lock.
	init := strings.Join(byName["state"].Command, "\n")
	for _, want := range []string{"flock\n/var/lib/dra-voip-executor/lock\nsh\n", "\nchgrp 10002 . lock\nchmod 770 .\nchmod 660 lock\n", "|| chmod 644 state.json\n"} {
		if !strings.Contains(init, want) {
			t.Errorf("state: command\n%s\nwant %q", init, want)
		}
	}
}

// PostgreSQL trusts no one and listens only on a socket that Kamailio and
// the executor alone share with it: a TCP listener on the host network
// would be open to every process of the node.
func TestKamailioDatabase(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t), "Deployment", "kamailio", &d)
	p := d.Spec.Template.Spec
	var sock []string
	var pg, k, db corev1.Container
	for _, c := range append(slices.Clone(p.InitContainers), p.Containers...) {
		for _, e := range c.Env {
			if strings.Contains(e.Value, "trust") {
				t.Errorf("container %s: env %s=%s", c.Name, e.Name, e.Value)
			}
		}
		if cmd := slices.Concat(c.Command, c.Args); strings.Contains(strings.Join(cmd, " "), "trust") {
			t.Errorf("container %s: command %q", c.Name, cmd)
		}
		for _, m := range c.VolumeMounts {
			if m.Name == "pgsock" {
				sock = append(sock, c.Name+":"+m.MountPath)
			}
		}
		switch c.Name {
		case "postgres":
			pg = c
		case "kamailio":
			k = c
		case "database":
			db = c
		}
	}
	if want := []string{"postgres", "-c", "listen_addresses=", "-k", "/run/postgresql"}; !slices.Equal(pg.Command, want) || len(pg.Args) != 0 {
		t.Errorf("postgres: command %q, args %q, want %q", pg.Command, pg.Args, want)
	}
	if want := []string{"postgres:/run/postgresql", "kamailio:/run/postgresql", "executor:/run/postgresql"}; !slices.Equal(sock, want) {
		t.Errorf("pgsock mounted at %q, want %q", sock, want)
	}
	if !slices.Contains(k.Env, corev1.EnvVar{Name: "PGHOST", Value: "/run/postgresql"}) {
		t.Errorf("kamailio: env %+v, want PGHOST=/run/postgresql", k.Env)
	}
	// The only rule: peer, for kamailio, executor and postgres as kamailio.
	script := strings.Join(db.Command, "\n")
	for _, want := range []string{"echo 'local all kamailio peer map=pod' > $d/new/pg_hba.conf\n",
		`printf 'pod kamailio kamailio\npod executor kamailio\npod postgres kamailio\n' > $d/new/pg_ident.conf`} {
		if !strings.Contains(script, want) {
			t.Errorf("database: script\n%s\nwant the line %s", script, want)
		}
	}
	// PostgreSQL finds the name of Kamailio's user in its /etc/passwd.
	if !slices.ContainsFunc(pg.VolumeMounts, func(m corev1.VolumeMount) bool {
		return m.Name == "cfg" && m.MountPath == "/etc/passwd" && m.SubPath == "passwd" && m.ReadOnly
	}) {
		t.Errorf("postgres: mounts %+v, want cfg's passwd read-only at /etc/passwd", pg.VolumeMounts)
	}
	var cm corev1.ConfigMap
	get(t, mustRender(t), "ConfigMap", "kamailio-cfg", &cm)
	for _, want := range []string{"root:x:0:", "postgres:x:70:", "kamailio:x:10002:", "executor:x:10003:"} {
		if !strings.Contains("\n"+cm.Data["passwd"], "\n"+want) {
			t.Errorf("passwd %q, want a line %s", cm.Data["passwd"], want)
		}
	}
}

// The executor's identity follows kamailio.namespace into its binding and
// the admission policies.
func TestKamailioNamespace(t *testing.T) {
	objs := mustRender(t, "--set", "kamailio.namespace=kam2")
	if _, ok := grants(t, objs)["kam2/voip-kamailio-executor"]; !ok {
		t.Errorf("no grants for kam2/voip-kamailio-executor")
	}
	n := 0
	for _, o := range objs {
		if o.kind != "ValidatingAdmissionPolicy" {
			continue
		}
		n += strings.Count(string(o.raw), "'system:serviceaccount:kam2:voip-kamailio-executor'")
		if strings.Contains(string(o.raw), "system:serviceaccount:kamailio:") {
			t.Errorf("ValidatingAdmissionPolicy %s names the executor in namespace kamailio", o.name)
		}
	}
	if n == 0 {
		t.Errorf("no ValidatingAdmissionPolicy names the executor in kam2")
	}
}

// Kamailio is ready while the executor marks its ctl calls, the executor
// while its record has Kamailio open, and PostgreSQL ready and alive while
// it accepts connections on its socket. Kamailio has no liveness probe:
// its ctl handler may wait seconds for relays.
func TestKamailioProbes(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t), "Deployment", "kamailio", &d)
	pgReady := []string{"pg_isready", "-q", "-h", "/run/postgresql", "-U", "kamailio", "-d", "kamailio"}
	want := map[string][2][]string{
		"postgres": {pgReady, pgReady},
		"kamailio": {{"sh", "-c", "now=$(date +%s) && m=$(stat -c %Y /run/dra-voip-ready/ctl) && [ $((now - m)) -lt 30 ]"}, nil},
		"executor": {{"/usr/local/bin/voip-kamailio-executor", "--probe", "--dir=/var/lib/dra-voip-executor"}, nil},
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		w, ok := want[c.Name]
		if !ok {
			continue
		}
		delete(want, c.Name)
		for i, p := range []*corev1.Probe{c.ReadinessProbe, c.LivenessProbe} {
			var got []string
			if p != nil && p.Exec != nil {
				got = p.Exec.Command
			}
			if !slices.Equal(got, w[i]) {
				t.Errorf("container %s: probe %d %+v, want %q (readiness, then liveness)", c.Name, i, p, w[i])
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("no containers %v", want)
	}
}

// The executor's probe runs every 2 s and one failure takes the Pod out,
// so a record that stays closed shows at the next probe.
func TestKamailioExecutorProbeTiming(t *testing.T) {
	p := executor(t, mustRender(t)).ReadinessProbe
	if p == nil || p.PeriodSeconds != 2 || p.TimeoutSeconds != 5 || p.FailureThreshold != 1 {
		t.Errorf("executor readiness probe %+v, want periodSeconds 2, timeoutSeconds 5 and failureThreshold 1", p)
	}
}

// Kamailio's readiness probe passes on a mark written in the last 30 s
// and fails on an older one or none.
func TestKamailioReadyProbe(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t), "Deployment", "kamailio", &d)
	var cmd []string
	for _, c := range d.Spec.Template.Spec.Containers {
		if c.Name == "kamailio" && c.ReadinessProbe != nil && c.ReadinessProbe.Exec != nil {
			cmd = c.ReadinessProbe.Exec.Command
		}
	}
	if len(cmd) != 3 || !strings.Contains(cmd[2], "/run/dra-voip-ready/ctl") {
		t.Fatalf("kamailio readiness command %q, want sh -c on /run/dra-voip-ready/ctl", cmd)
	}
	mark := filepath.Join(t.TempDir(), "ctl")
	probe := func() error {
		return exec.CommandContext(t.Context(), cmd[0], cmd[1], strings.ReplaceAll(cmd[2], "/run/dra-voip-ready/ctl", mark)).Run()
	}
	if err := probe(); err == nil {
		t.Errorf("probe passed with no mark")
	}
	if err := os.WriteFile(mark, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := probe(); err != nil {
		t.Errorf("probe on a new mark: %v", err)
	}
	// A date that fails must not leave the age at minus the mark's time.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "date"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := probe(); err == nil {
		t.Errorf("probe passed on a new mark while date fails")
	}
	t.Setenv("PATH", strings.TrimPrefix(os.Getenv("PATH"), bin+string(os.PathListSeparator)))
	old := time.Now().Add(-31 * time.Second)
	if err := os.Chtimes(mark, old, old); err != nil {
		t.Fatal(err)
	}
	if err := probe(); err == nil {
		t.Errorf("probe passed on a mark 31 s old")
	}
}

// kamailio.strictSource and kamailio.portLatching false start Kamailio
// without their defines, for an upgrade from relays that refuse the flags.
func TestKamailioRelayFlagsOff(t *testing.T) {
	for value, kept := range map[string]string{"strictSource": "WITH_PORT_LATCHING", "portLatching": "WITH_STRICT_SOURCE"} {
		var d appsv1.Deployment
		get(t, mustRender(t, "--set", "kamailio."+value+"=false"), "Deployment", "kamailio", &d)
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name == "kamailio" && !slices.Equal(c.Args, []string{"-f", "/cfg/g2.cfg", "-M", "16", "-m", "512", "-l", "udp:192.0.2.1:5060", "-A", kept}) {
				t.Errorf("%s false: kamailio args %q, want only %s", value, c.Args, kept)
			}
		}
	}
}

// Each value of a g2.cfg define adds it to Kamailio's arguments and must be
// a boolean, and every define of g2.cfg has a value.
func TestKamailioDefines(t *testing.T) {
	defines := map[string]string{
		"rollback":       "WITH_ROLLBACK",
		"codecChange":    "WITH_CODEC_CHANGE",
		"fork":           "WITH_FORK",
		"natAlias":       "WITH_NAT_ALIAS",
		"srtp":           "WITH_SRTP",
		"dtls":           "WITH_DTLS",
		"updateRefresh":  "WITH_UPDATE_REFRESH",
		"intermediaries": "WITH_INTERMEDIARIES",
	}
	have := map[string]bool{"WITH_STRICT_SOURCE": true, "WITH_PORT_LATCHING": true}
	for value, define := range defines {
		have[define] = true
		if !strings.Contains(string(kamailio.G2), "def "+define+"\n") {
			t.Errorf("g2.cfg has no %s", define)
		}
		var d appsv1.Deployment
		get(t, mustRender(t, "--set", "kamailio."+value+"=true"), "Deployment", "kamailio", &d)
		want := []string{"-f", "/cfg/g2.cfg", "-M", "16", "-m", "512", "-l", "udp:192.0.2.1:5060", "-A", "WITH_STRICT_SOURCE", "-A", "WITH_PORT_LATCHING", "-A", define}
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name == "kamailio" && !slices.Equal(c.Args, want) {
				t.Errorf("kamailio.%s true: args %q, want %q", value, c.Args, want)
			}
		}
		refused := "kamailio." + value + ` must be true or false, not the string "false"`
		if _, err := render(t, "--set-string", "kamailio."+value+"=false"); err == nil || !strings.Contains(err.Error(), refused) {
			t.Errorf("kamailio.%s a string: %v, want %q", value, err, refused)
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^#!ifn?def (WITH_\w+)$`).FindAllStringSubmatch(string(kamailio.G2), -1) {
		if !have[m[1]] {
			t.Errorf("g2.cfg's %s has no chart value", m[1])
		}
	}
}

// With kamailio.intermediaries the executor does not reload the UA list.
func TestKamailioIntermediariesNoReload(t *testing.T) {
	var d appsv1.Deployment
	get(t, mustRender(t, "--set", "kamailio.intermediaries=true"), "Deployment", "kamailio", &d)
	for _, c := range d.Spec.Template.Spec.Containers {
		if strings.Contains(strings.Join(c.Args, " "), "ua-list") {
			t.Errorf("%s: args %q, want no --ua-list", c.Name, c.Args)
		}
	}
}

// The chart refuses the lines that keep Kamailio from starting, and none
// that Kamailio takes.
func TestKamailioUALines(t *testing.T) {
	const good = "1 192.0.2.1 32 5060\n"
	const address, mask = "has no address after the group", "has a mask above 32"
	for line, want := range map[string]string{"1": address, " 1\t": address, "1 # UA": address, "1#": address,
		"1 192.0.2.2 33": mask, "2\t192.0.2.2 64 0": mask, "1 192.0.2.0 255 5060 # net": mask, "1 192.0.2.2 100x": mask,
		"1 192.0.2.2 033": mask, "1 192.0.2.256 33": mask, "192.0.2.2 5060": mask} {
		_, err := render(t, "--set", "kamailio.uaList="+good+line)
		if want := fmt.Sprintf("kamailio.uaList: %q %s", line, want); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("render %q: %v, want %q", line, err, want)
		}
	}
	mustRender(t, "--set", "kamailio.uaList=# 1\n\n1 192.0.2.1\n1 192.0.2.2 # 33\n1 192.0.2.0 24 0 net\n1 192.0.2.3 0\n1 192.0.2.4 32 65536\n"+
		"1 192.0.2.256 32\n1 192.0.2 33\n1 192.0.2.7.8 33\n1 sip.example.org 99\n192.0.2.5 32 0\n1 2001:db8::1 64\n1 192.0.2.6 # 1\n")
}

// hashTableValues returns the args of helm template for a values file
// that sets kamailio.hashTableTout to v, written as YAML.
func hashTableValues(t *testing.T, v string) []string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, []byte("kamailio:\n  hashTableTout: "+v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"-f", f}
}

// kamailio.hashTableTout passes g2.cfg's HASH_TABLE_TOUT, a number of
// seconds, to Kamailio; 0 passes none.
func TestKamailioHashTableTout(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--set", "kamailio.hashTableTout=300"}, "HASH_TABLE_TOUT=300"},
		{hashTableValues(t, "300"), "HASH_TABLE_TOUT=300"},
		{hashTableValues(t, "1000000"), "HASH_TABLE_TOUT=1000000"},
		{hashTableValues(t, "0"), ""},
		{hashTableValues(t, `"0"`), ""},
	} {
		var d appsv1.Deployment
		get(t, mustRender(t, c.args...), "Deployment", "kamailio", &d)
		want := []string{"-f", "/cfg/g2.cfg", "-M", "16", "-m", "512", "-l", "udp:192.0.2.1:5060", "-A", "WITH_STRICT_SOURCE", "-A", "WITH_PORT_LATCHING"}
		if c.want != "" {
			want = append(want, "-A", c.want)
		}
		for _, k := range d.Spec.Template.Spec.Containers {
			if k.Name == "kamailio" && !slices.Equal(k.Args, want) {
				t.Errorf("%q: kamailio args %q, want %q", c.args, k.Args, want)
			}
		}
	}
}

// kamailio.callLimitSeconds reaches Kamailio, as g2.cfg's CALL_LIMIT, and
// voip-controller; null passes it to neither.
func TestCallLimit(t *testing.T) {
	for v, want := range map[string]string{"600": "600", "14400": "14400", "null": ""} {
		objs := mustRender(t, "--set", "kamailio.callLimitSeconds="+v)
		var k, c appsv1.Deployment
		get(t, objs, "Deployment", "kamailio", &k)
		get(t, objs, "Deployment", "voip-controller", &c)
		i := slices.IndexFunc(k.Spec.Template.Spec.Containers, func(c corev1.Container) bool { return c.Name == "kamailio" })
		kargs, cargs := k.Spec.Template.Spec.Containers[i].Args, c.Spec.Template.Spec.Containers[0].Args
		if want == "" {
			if s := strings.Join(slices.Concat(kargs, cargs), " "); strings.Contains(s, "CALL_LIMIT") || strings.Contains(s, "--call-limit") {
				t.Errorf("%s: args %q, want no call limit", v, s)
			}
			continue
		}
		if !slices.Equal(kargs[len(kargs)-2:], []string{"-A", "CALL_LIMIT=" + want}) || !slices.Contains(cargs, "--call-limit="+want+"s") {
			t.Errorf("%s: kamailio args %q, voip-controller args %q; want %s s in both", v, kargs, cargs, want)
		}
	}
}

// With kamailio.intermediaries the chart refuses a malformed line of the UA
// list, and a line without the tag proxy that has the address of a proxy.
func TestTaggedUAList(t *testing.T) {
	const form = `%q must be a group, 1 or 2, an IPv4 address, then a mask from 1 to 32, a port and the tag ua or proxy if any, with no leading zeros`
	const both = "%q needs the tag proxy too, as %q has it"
	const network = "the network of %q has the address of %q: add the line %q"
	const inside = "the network of %q is inside that of %q: give each user agent in it a line with mask 32 instead"
	const every = "%q needs the tag proxy too, as %q has it and %q is for every port"
	const proxy = "1 192.0.2.9 32 5060 proxy"
	bad := func(line string) [2]string { return [2]string{proxy + "\n" + line, fmt.Sprintf(form, line)} }
	// untagged is refused beside the proxy.
	untagged := func(line string) [2]string { return [2]string{proxy + "\n" + line, fmt.Sprintf(both, line, proxy)} }
	covers := func(line, own string) [2]string {
		return [2]string{proxy + "\n" + line, fmt.Sprintf(network, line, proxy, own)}
	}
	for _, c := range [][2]string{
		// The last line is refused.
		untagged("2 192.0.2.9 32 0"),
		untagged("2 192.0.2.9 32"),
		untagged("2 192.0.2.9"),
		untagged("1 192.0.2.9 32 0"),
		untagged("1 192.0.2.9 32 5060 ua"),
		covers("2 192.0.2.0 24 0", "2 192.0.2.9 32 0 proxy"),
		covers("2 192.0.2.10 1", "2 192.0.2.9 32 0 proxy"),
		covers("2 192.0.2.10 30 0 ua", "2 192.0.2.9 32 0 proxy"),
		covers("1 192.0.2.0 24 5060", "1 192.0.2.9 32 0 proxy"),
		covers("1 192.0.2.0 24 5070", "1 192.0.2.9 32 0 proxy"),
		covers("1 192.0.2.8 31 5070", "1 192.0.2.9 32 0 proxy"),
		bad("2 192.0.2.9 32 00"),
		bad("1 192.0.2.9 32 05060"),
		bad("1 192.0.2.9 32 65536"),
		bad("2 192.0.2.09 32 0"),
		bad("2 192.0.2.256 32 0"),
		bad("2 192.0.2 24 0"),
		bad("2 192.0.2.0/24 0"),
		bad("2 192.0.2.0 33 0"),
		bad("2 0.0.0.0 0"),
		bad("1 192.0.2.9 0 5060"),
		bad("2 192.0.2.0 024 0"),
		bad("3 192.0.2.8 32 0"),
		bad("192.0.2.8 32 0"),
		bad("1 192.0.2.8 32 5060proxy"),
		bad("1 192.0.2.8 32 5060 ua proxy"),
		bad("1 192.0.2.8 32 Proxy"),
		bad("1 192.0.2.8 32 0 Proxy"),
		// The tag may follow the mask or the address.
		{"1 192.0.2.9 32 proxy\n1 192.0.2.9 32 5060", fmt.Sprintf(both, "1 192.0.2.9 32 5060", "1 192.0.2.9 32 proxy")},
		{"1 192.0.2.9 proxy\n1 192.0.2.9 32 5060", fmt.Sprintf(both, "1 192.0.2.9 32 5060", "1 192.0.2.9 proxy")},
		{"1 192.0.2.9 32 5060 # the proxy\n2 192.0.2.9 32 0 proxy", fmt.Sprintf(both, "1 192.0.2.9 32 5060 # the proxy", "2 192.0.2.9 32 0 proxy")},
		{proxy + "\n2 192.0.2.9 32 0\n1 192.0.2.7 32 0\n1 192.0.2.6 32 0 proxy", fmt.Sprintf(both, "2 192.0.2.9 32 0", proxy)},
		{"2 192.0.2.0 28 0 proxy\n2 192.0.2.0 24 0", fmt.Sprintf(both, "2 192.0.2.0 24 0", "2 192.0.2.0 28 0 proxy")},
		{"1 192.0.2.8 29 5060 proxy\n2 192.0.2.9 32 0", fmt.Sprintf(both, "2 192.0.2.9 32 0", "1 192.0.2.8 29 5060 proxy")},
		{"1 192.0.2.9 0 5060 proxy\n2 192.0.2.9 32 0", fmt.Sprintf(form, "1 192.0.2.9 0 5060 proxy")},
		{proxy + "\n2 192.0.2.9 32 0 proxy\n2 192.0.2.9 0 0", fmt.Sprintf(form, "2 192.0.2.9 0 0")},
		{"1 192.0.2.8 29 5060 proxy\n1 192.0.2.0 24 5070", fmt.Sprintf(both, "1 192.0.2.0 24 5070", "1 192.0.2.8 29 5060 proxy")},
		{"1 192.0.2.8 29 5060 proxy\n1 192.0.2.8 29 5070", fmt.Sprintf(both, "1 192.0.2.8 29 5070", "1 192.0.2.8 29 5060 proxy")},
		// Its own line of group 2 does not count for a network of group 1.
		{"2 192.0.2.9 32 0 proxy\n1 192.0.2.0 24 0", fmt.Sprintf(network, "1 192.0.2.0 24 0", "2 192.0.2.9 32 0 proxy", "1 192.0.2.9 32 0 proxy")},
		// A line of group 2 for every port does not count for it either.
		{"1 192.0.2.0 24 5060\n1 192.0.2.9 32 5080 proxy\n2 192.0.0.0 16 0 proxy", fmt.Sprintf(network, "1 192.0.2.0 24 5060", "1 192.0.2.9 32 5080 proxy", "1 192.0.2.9 32 0 proxy")},
		{"1 192.0.2.0 24 5060 proxy\n2 192.0.2.8 29 0", fmt.Sprintf(both, "2 192.0.2.8 29 0", "1 192.0.2.0 24 5060 proxy")},
		{"1 192.0.2.8 29 5060\n1 192.0.2.0 24 5060 proxy", fmt.Sprintf(inside, "1 192.0.2.8 29 5060", "1 192.0.2.0 24 5060 proxy")},
		{"1 192.0.2.0 24 5060 proxy\n1 192.0.2.8 29 5060", fmt.Sprintf(inside, "1 192.0.2.8 29 5060", "1 192.0.2.0 24 5060 proxy")},
		{"1 192.0.2.8 29 0\n2 192.0.2.0 24 0 proxy", fmt.Sprintf(inside, "1 192.0.2.8 29 0", "2 192.0.2.0 24 0 proxy")},
		{"2 192.0.2.8 29 0\n2 192.0.2.0 24 0 proxy", fmt.Sprintf(inside, "2 192.0.2.8 29 0", "2 192.0.2.0 24 0 proxy")},
		// An address in group 2 is known without its port.
		{proxy + "\n1 192.0.2.9 32 5070\n2 192.0.2.0 24 0 proxy", fmt.Sprintf(every, "1 192.0.2.9 32 5070", proxy, "2 192.0.2.0 24 0 proxy")},
		{"1 192.0.2.8 29 5060 proxy\n1 192.0.2.9 32 5070\n2 192.0.2.8 29 0 proxy", fmt.Sprintf(every, "1 192.0.2.9 32 5070", "1 192.0.2.8 29 5060 proxy", "2 192.0.2.8 29 0 proxy")},
		{"1 192.0.2.8 29 0 proxy\n1 192.0.2.9 32 5070\n2 192.0.2.9", fmt.Sprintf(every, "1 192.0.2.9 32 5070", "1 192.0.2.8 29 0 proxy", "2 192.0.2.9")},
	} {
		_, err := render(t, "--set", "kamailio.intermediaries=true", "--set", "kamailio.uaList="+c[0])
		if want := "kamailio.uaList: " + c[1]; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("render %q: %v, want %q", c[0], err, want)
		}
	}
	for _, list := range []string{
		"# UAs\n\n" + proxy + " # SBC\n  2\t192.0.2.9 32 0 proxy# SBC\n\n",
		// A user agent may use another port of a proxy's address.
		proxy + "\n1 192.0.2.9 32 5070",
		proxy + "\n2 192.0.2.0 24 0\n2 192.0.2.9 32 0 proxy",
		proxy + "\n1 192.0.2.0 24 5070\n1 192.0.2.9 32 0 proxy",
		// Kamailio uses no line of group 2 for one port.
		proxy + "\n2 192.0.2.0 24 5060",
		proxy + "\n2 192.0.2.9 32 5060",
		"1 192.0.2.0 24 5060 proxy\n2 192.0.2.8 29 5070",
		proxy + "\n1 192.0.2.8\n2 192.0.2.8 32\n2 198.51.100.0 24 0\n1 192.0.2.12 30 5060",
		"1 192.0.2.0 28 0 proxy\n1 192.0.2.16 29 0",
		proxy + "\n1 192.0.2.9 24 5070\n1 192.0.2.9 32 0 proxy\n2 192.0.2.9 32 0 proxy",
		proxy + "\n1 192.0.2.9 32 5070\n2 192.0.2.16 28 0 proxy\n2 192.0.2.9 32 5060 proxy",
		// Or an address of its own in a network of proxies.
		"1 192.0.2.8 29 5060 proxy\n1 192.0.2.9 32 0\n2 192.0.2.8 29 0 proxy\n2 192.0.2.9 32 5070",
		"1 192.0.2.8 29 5060 proxy\n1 192.0.2.9 32 5060\n2 192.0.2.8 29 0 proxy",
		"1 192.0.2.9 32 5060\n1 192.0.2.10 32 5070 proxy\n2 192.0.2.8 29 0 proxy",
		"1 192.0.2.8 29 0 proxy\n1 192.0.2.8 32 5060 ua",
		"1 192.0.2.8 29 0 proxy\n2 192.0.2.9 32 0",
		"1 192.0.2.8 29 5060 proxy\n1 192.0.2.9 32 0\n2 192.0.2.10 32 5060\n2 192.0.2.16 32 0",
		"1 192.0.2.8 29 5060 proxy\n2 192.0.2.9 32 0 proxy",
		"2 192.0.2.8 29 5060 proxy\n2 192.0.2.9 32 0",
	} {
		mustRender(t, "--set", "kamailio.intermediaries=true", "--set", "kamailio.uaList="+list)
	}
	// Without it Kamailio reads no tag.
	mustRender(t, "--set", "kamailio.uaList="+proxy+"\n2 192.0.2.9 32 0")
}

func TestKamailioValues(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--set", "kamailio.listen=192.0.2.1"}, `kamailio.listen must be IPv4:port, not "192.0.2.1"`},
		{[]string{"--set", "kamailio.listen=192.0.2.1:1023"}, `its port must be 1024 or above, not "192.0.2.1:1023"`},
		{[]string{"--set", "kamailio.uaList="}, "kamailio.uaList: list the UAs' addresses"},
		{[]string{"--set", "kamailio.srtp=true", "--set", "kamailio.dtls=true"}, "kamailio.srtp and kamailio.dtls: set one, not both"},
		{[]string{"--set", "images.executor="}, `images.executor must be NAME@sha256:<64 hex>, not ""`},
		{[]string{"--set", "kamailio.hashTableTout=x"}, `kamailio.hashTableTout must be a whole number from 0 to 999999999, not "x"`},
		{[]string{"--set", "kamailio.hashTableTout=-1"}, `kamailio.hashTableTout must be a whole number from 0 to 999999999, not "-1"`},
		{[]string{"--set", "kamailio.callLimitSeconds=59"}, `kamailio.callLimitSeconds must be a number of seconds from 60 to 14400, not "59"`},
		{[]string{"--set", "kamailio.callLimitSeconds=14401"}, `kamailio.callLimitSeconds must be a number of seconds from 60 to 14400, not "14401"`},
		{[]string{"--set", "kamailio.callLimitSeconds=1h"}, `kamailio.callLimitSeconds must be a number of seconds from 60 to 14400, not "1h"`},
		{hashTableValues(t, "1.5"), `kamailio.hashTableTout must be a whole number from 0 to 999999999, not "1.5"`},
		{[]string{"--set-string", "kamailio.strictSource=false"}, `kamailio.strictSource must be true or false, not the string "false"`},
		{[]string{"--set-string", "kamailio.portLatching=false"}, `kamailio.portLatching must be true or false, not the string "false"`},
		{[]string{"--set", "kamailio.rollback=off"}, `kamailio.rollback must be true or false, not the string "off"`},
		{[]string{"--set", "kamailio.rollback=0"}, `kamailio.rollback must be true or false, not the int64 "0"`},
	} {
		if _, err := render(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("render %q: %v, want %q", c.args, err, c.want)
		}
	}
	// A value may be unset.
	mustRender(t, "--set", "kamailio.codecChange=null")
	// None of it with witness source none.
	for _, o := range mustRender(t, "--set", "witness.source=none", "--set", "kamailio.listen=", "--set", "images.executor=") {
		if o.namespace == "kamailio" {
			t.Errorf("with witness source none: %s %s/%s", o.kind, o.namespace, o.name)
		}
	}
}

// With witness source kamailio the chart creates the instance's ControlTerm
// at term 0, kept by helm, and voip-controller leads it.
func TestKamailioControlTerm(t *testing.T) {
	objs := mustRender(t)
	var ct v1alpha1.ControlTerm
	get(t, objs, "ControlTerm", "kamailio-0", &ct)
	if ct.Spec.Term != 0 || ct.Annotations["helm.sh/resource-policy"] != "keep" {
		t.Errorf("ControlTerm spec %+v, annotations %v; want term 0, kept", ct.Spec, ct.Annotations)
	}
	var d appsv1.Deployment
	get(t, objs, "Deployment", "voip-controller", &d)
	if args := d.Spec.Template.Spec.Containers[0].Args; !slices.Contains(args, "--control-term=kamailio-0") {
		t.Errorf("voip-controller args %q, want --control-term=kamailio-0", args)
	}
	for _, o := range mustRender(t, "--set", "witness.source=none") {
		if o.kind == "ControlTerm" {
			t.Errorf("with witness source none: ControlTerm %s", o.name)
		}
	}
}
