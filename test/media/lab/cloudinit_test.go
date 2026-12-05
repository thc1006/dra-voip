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
	"encoding/json"
	"fmt"
	"testing"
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
		"map[macaddress:52:54:00:4d:00:16]|media0|[10.77.0.22/24 10.77.0.24/24 10.77.0.25/24]|[map[to:192.0.2.0/24 type:blackhole]]|map[]" {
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
