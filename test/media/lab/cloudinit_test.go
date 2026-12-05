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
