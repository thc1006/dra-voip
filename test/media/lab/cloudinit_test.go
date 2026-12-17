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

package lab

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	labfiles "github.com/thc1006/dra-voip/hack/lab"
)

func seedInput(t *testing.T, vm string) SeedInput {
	t.Helper()
	v, err := G0b().VM(vm)
	if err != nil {
		t.Fatal(err)
	}
	return SeedInput{
		VM:             v,
		BuildID:        "lab-20261206T010203Z-ab12",
		User:           "dravoip",
		AuthorizedKey:  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOperator lab",
		HostKeyPrivate: "-----BEGIN OPENSSH PRIVATE KEY-----\nb3Blbn<&>\n-----END OPENSSH PRIVATE KEY-----\n",
		HostKeyPublic:  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHost root@cp",
		Versions:       DefaultVersions(),
	}
}

func TestMetaData(t *testing.T) {
	b, err := MetaData(seedInput(t, "worker-b"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 || m["instance-id"] != "dravoip-lab-worker-b-lab-20261206T010203Z-ab12" || m["local-hostname"] != "worker-b" {
		t.Errorf("meta-data %v", m)
	}
	in := seedInput(t, "cp")
	in.BuildID = "a b"
	if _, err := MetaData(in); err == nil {
		t.Error("a build ID with a space did not fail")
	}
}

type netConfig struct {
	Version   int
	Ethernets map[string]struct {
		Match       map[string]string
		SetName     string `json:"set-name"`
		Addresses   []string
		LinkLocal   *[]string `json:"link-local"`
		AcceptRA    *bool     `json:"accept-ra"`
		Routes      []map[string]string
		Nameservers map[string][]string
	}
}

func networkConfig(t *testing.T, vm string) netConfig {
	t.Helper()
	l := G0b()
	v, err := l.VM(vm)
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.NetworkConfig(v)
	if err != nil {
		t.Fatal(err)
	}
	var c netConfig
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatalf("%v in\n%s", err, b)
	}
	if c.Version != 2 || len(c.Ethernets) != 2 {
		t.Fatalf("version %d with %d ethernets", c.Version, len(c.Ethernets))
	}
	return c
}

func TestNetworkConfig(t *testing.T) {
	m := networkConfig(t, "ua-1").Ethernets["mgmt0"]
	if fmt.Sprintf("%v|%s|%v|%v|%v", m.Match, m.SetName, m.Addresses, m.Routes, m.Nameservers) !=
		"map[macaddress:52:54:00:4e:00:15]|mgmt0|[10.78.0.21/24]|[map[to:default via:10.78.0.1]]|map[addresses:[10.78.0.1]]" {
		t.Errorf("ua-1 mgmt0 = %+v", m)
	}
	e := networkConfig(t, "ua-2").Ethernets["media0"]
	if fmt.Sprintf("%v|%s|%v|%v|%v", e.Match, e.SetName, e.Addresses, e.Routes, e.Nameservers) !=
		"map[macaddress:52:54:00:4d:00:16]|media0|[10.77.0.22/24 10.77.0.24/24]|[map[to:192.0.2.0/24 type:blackhole]]|map[]" {
		t.Errorf("ua-2 media0 = %+v", e)
	}
	for _, vm := range []string{"cp", "worker-a", "worker-b"} {
		if e := networkConfig(t, vm).Ethernets["media0"]; e.Routes != nil || e.Nameservers != nil || len(e.Addresses) != 1 {
			t.Errorf("%s media0 = %+v", vm, e)
		}
	}
	// No IPv6 link-local address and no router advertisements: netplan
	// enables IPv6 link-local when link-local is missing, and takes the
	// kernel's accept_ra when accept-ra is.
	for _, vm := range G0b().Names() {
		for name, e := range networkConfig(t, vm).Ethernets {
			if e.LinkLocal == nil || len(*e.LinkLocal) != 0 || e.AcceptRA == nil || *e.AcceptRA {
				t.Errorf("%s %s: link-local %v, accept-ra %v; want [] and false", vm, name, e.LinkLocal, e.AcceptRA)
			}
		}
	}
	v, _ := G0b().VM("cp")
	v.Media = nil
	if _, err := G0b().NetworkConfig(v); err == nil {
		t.Error("a VM without a lab-media address did not fail")
	}
}

type userData struct {
	Hostname       string
	ManageEtcHosts bool `json:"manage_etc_hosts"`
	Users          []struct {
		Name              string
		Sudo              string
		LockPasswd        bool     `json:"lock_passwd"`
		SSHAuthorizedKeys []string `json:"ssh_authorized_keys"`
	}
	SSHPwauth      *bool             `json:"ssh_pwauth"`
	DisableRoot    bool              `json:"disable_root"`
	SSHKeys        map[string]string `json:"ssh_keys"`
	SSHGenKeyTypes *[]string         `json:"ssh_genkeytypes"`
	PackageUpdate  *bool             `json:"package_update"`
	PackageUpgrade *bool             `json:"package_upgrade"`
	Packages       []string
	WriteFiles     []struct{ Path, Content, Owner, Permissions string } `json:"write_files"`
	Runcmd         [][]string
}

func readUserData(t *testing.T, in SeedInput) (userData, labfiles.VMFiles) {
	t.Helper()
	files, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := UserData(in, files)
	if err != nil {
		t.Fatal(err)
	}
	rest, ok := strings.CutPrefix(string(b), "#cloud-config\n")
	var u userData
	if !ok || json.Unmarshal([]byte(rest), &u) != nil {
		t.Fatalf("user-data is not #cloud-config and JSON:\n%s", b)
	}
	return u, files
}

func TestUserData(t *testing.T) {
	for _, vm := range []string{"cp", "ua-1"} {
		in := seedInput(t, vm)
		u, files := readUserData(t, in)
		if u.Hostname != vm || !u.ManageEtcHosts || u.SSHPwauth == nil || *u.SSHPwauth || !u.DisableRoot {
			t.Errorf("%s: hostname %q, manage_etc_hosts %v, ssh_pwauth %v, disable_root %v", vm, u.Hostname, u.ManageEtcHosts, u.SSHPwauth, u.DisableRoot)
		}
		if len(u.Users) != 1 || u.Users[0].Name != "dravoip" || u.Users[0].Sudo != "ALL=(ALL) NOPASSWD:ALL" ||
			!u.Users[0].LockPasswd || !slices.Equal(u.Users[0].SSHAuthorizedKeys, []string{in.AuthorizedKey}) {
			t.Errorf("%s: users %+v", vm, u.Users)
		}
		// cloud-init 25.1.4's schema wants at least one ssh_genkeytypes item
		// and reports an empty list as degraded; with ssh_keys set the key
		// is not read at all.
		if !maps.Equal(u.SSHKeys, map[string]string{"ed25519_private": in.HostKeyPrivate, "ed25519_public": in.HostKeyPublic}) ||
			u.SSHGenKeyTypes != nil {
			t.Errorf("%s: ssh_keys %v, ssh_genkeytypes %v", vm, u.SSHKeys, u.SSHGenKeyTypes)
		}
		if u.PackageUpdate == nil || *u.PackageUpdate || u.PackageUpgrade == nil || *u.PackageUpgrade || u.Packages != nil {
			t.Errorf("%s: package_update %v, package_upgrade %v, packages %v", vm, u.PackageUpdate, u.PackageUpgrade, u.Packages)
		}
		want := []string{
			"/etc/dravoip/versions.env root:root 0644 " + string(in.Versions.Env()),
			"/usr/local/sbin/dravoip-install root:root 0755 " + string(files.Install),
			"/etc/cloud/cloud.cfg.d/99-dravoip-network.cfg root:root 0644 network: {config: disabled}\n",
		}
		if vm == "cp" {
			want = append(want, "/etc/systemd/system/containerd.service root:root 0644 "+string(files.ContainerdUnit))
		}
		var got []string
		for _, f := range u.WriteFiles {
			got = append(got, f.Path+" "+f.Owner+" "+f.Permissions+" "+f.Content)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: write_files\n%q\nwant\n%q", vm, got, want)
		}
		role := map[string]string{"cp": "control-plane", "ua-1": "ua"}[vm]
		if fmt.Sprint(u.Runcmd) != "[[/usr/local/sbin/dravoip-install "+role+" dravoip]]" {
			t.Errorf("%s: runcmd %q", vm, u.Runcmd)
		}
	}
}

func TestUserDataNoHTMLEscape(t *testing.T) {
	files, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	b, err := UserData(seedInput(t, "ua-2"), files)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `b3Blbn<&>`) || strings.Contains(string(b), `\u003c`) || strings.Contains(string(b), `\u0026`) {
		t.Errorf("user data escapes < or &:\n%s", b)
	}
}

func TestUserDataRejects(t *testing.T) {
	files, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(*SeedInput){
		"RSA authorized key":  func(in *SeedInput) { in.AuthorizedKey = "ssh-rsa AAAAB3Nza lab" },
		"empty key":           func(in *SeedInput) { in.AuthorizedKey = "" },
		"PEM host key":        func(in *SeedInput) { in.HostKeyPrivate = "-----BEGIN PRIVATE KEY-----\nx\n" },
		"RSA host public key": func(in *SeedInput) { in.HostKeyPublic = "ssh-rsa AAAAB3Nza root@cp" },
		"user with a space":   func(in *SeedInput) { in.User = "dra voip" },
		"two authorized keys": func(in *SeedInput) { in.AuthorizedKey += "\nssh-rsa AAAAB3Nza evil" },
		"newline in host key": func(in *SeedInput) { in.HostKeyPublic += "\nssh-ed25519 AAAAC3Nza other" },
		"CR in key":           func(in *SeedInput) { in.AuthorizedKey += "\r" },
		"key without base64":  func(in *SeedInput) { in.AuthorizedKey = "ssh-ed25519 lab!" },
		"key type only":       func(in *SeedInput) { in.HostKeyPublic = "ssh-ed25519 " },
		"no user":             func(in *SeedInput) { in.User = "" },
	} {
		in := seedInput(t, "cp")
		set(&in)
		if _, err := UserData(in, files); err == nil {
			t.Errorf("%s did not fail", name)
		}
	}
}

// cloudInitVersion is the cloud-init of BaseImageName. Another version has
// another schema.
const cloudInitVersion = "25.1.4"

// TestCloudInitSchema runs cloud-init's own schema check on the user data
// and network config of each lab VM, with the cloud-init that
// DRAVOIP_CLOUD_INIT names, or else the one on PATH. Where that one is no
// command or not of the lab's version, the test fails when it was named or
// in CI, which fetches it, and skips otherwise.
func TestCloudInitSchema(t *testing.T) {
	named := os.Getenv("DRAVOIP_CLOUD_INIT")
	skip := t.Skipf
	if named != "" || os.Getenv("CI") == "true" {
		skip = t.Fatalf
	}
	bin, err := exec.LookPath(cmp.Or(named, "cloud-init"))
	if err != nil {
		skip("no cloud-init: %v", err)
	}
	if out, err := exec.Command(bin, "--version").Output(); err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), " "+cloudInitVersion) {
		skip("%s --version: %q, %v; want %s", bin, out, err, cloudInitVersion)
	}
	files, err := labfiles.Load()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, vm := range G0b().Names() {
		v, _ := G0b().VM(vm)
		user, uerr := UserData(seedInput(t, vm), files)
		network, nerr := G0b().NetworkConfig(v)
		if err := errors.Join(uerr, nerr); err != nil {
			t.Fatal(err)
		}
		for kind, b := range map[string][]byte{"cloud-config": user, "network-config": network} {
			path := filepath.Join(dir, vm+"-"+kind)
			if err := os.WriteFile(path, b, 0o644); err != nil {
				t.Fatal(err)
			}
			// cloud-init exits 0 when it skips the check, as for a network
			// config of version 2 on a host with netplan but not its API.
			out, err := exec.Command(bin, "schema", "--schema-type", kind, "--config-file", path).CombinedOutput()
			if err != nil || strings.Contains(string(out), "Skipping") || !strings.Contains(string(out), "Valid schema") {
				t.Errorf("%s %s: %v\n%s", vm, kind, err, out)
			}
		}
	}
	// Without netplan's API, and with no netplan on the host, cloud-init
	// checks a network config with its own JSON schema, which takes this.
	bad := filepath.Join(dir, "bad-network-config")
	if err := os.WriteFile(bad, []byte("network:\n  version: 2\n  ethernets:\n    e:\n      addresses: [10.78.0.300/24]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(bin, "schema", "--schema-type", "network-config", "--config-file", bad).CombinedOutput(); err == nil || !strings.Contains(string(out), "Invalid") {
		t.Errorf("address 10.78.0.300/24: %v\n%s\nwant it refused by netplan's parser", err, out)
	}
}

// TestCloudInitLibraries checks that netplan's library and its Python
// module, run by the bundle of hack/fetch-cloud-init.sh that
// DRAVOIP_CLOUD_INIT names, load every shared library from that bundle:
// one from the host could be missing or too old on another runner. In CI,
// which fetches the bundle, the test fails without it.
func TestCloudInitLibraries(t *testing.T) {
	named := os.Getenv("DRAVOIP_CLOUD_INIT")
	dir := filepath.Dir(named)
	lib := filepath.Join(dir, "root/usr/lib/x86_64-linux-gnu")
	loader := filepath.Join(lib, "ld-linux-x86-64.so.2")
	if _, err := os.Stat(loader); named == "" || err != nil {
		skip := t.Skipf
		if os.Getenv("CI") == "true" {
			skip = t.Fatalf
		}
		skip("DRAVOIP_CLOUD_INIT %q names no fetched bundle: %v", named, err)
	}
	for _, f := range []string{filepath.Join(lib, "libnetplan.so.1"),
		filepath.Join(dir, "root/usr/lib/python3/dist-packages/netplan/_netplan_cffi.abi3.so")} {
		out, err := exec.Command(loader, "--library-path", lib, "--list", f).CombinedOutput()
		if err != nil {
			t.Fatalf("%s --list %s: %v\n%s", loader, f, err, out)
		}
		for l := range strings.Lines(string(out)) {
			// A line names a library and, after "=>", where it loads from;
			// the vDSO has no file.
			_, path, ok := strings.Cut(l, "=> ")
			path, _, _ = strings.Cut(path, " (")
			if strings.Contains(l, "linux-vdso") || !ok && strings.HasPrefix(strings.TrimSpace(l), dir) {
				continue
			}
			if !strings.HasPrefix(path, dir+"/") {
				t.Errorf("%s: %s", filepath.Base(f), strings.TrimSpace(l))
			}
		}
	}
}
