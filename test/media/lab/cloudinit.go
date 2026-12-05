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
	"bytes"
	"encoding/json"
)

// SeedInput is what the cloud-init seed of one VM holds besides its files.
// HostKeyPrivate and HostKeyPublic are the VM's ed25519 SSH host key, made
// for each build so that known_hosts can pin it before the first boot.
type SeedInput struct {
	VM                                                          VM
	BuildID, User, AuthorizedKey, HostKeyPrivate, HostKeyPublic string
	Versions                                                    Versions
}

// writeJSON encodes v after prefix as JSON, which YAML readers take too,
// indented by two spaces and without HTML escapes.
func writeJSON(prefix string, v any) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(prefix)
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// MetaData returns the NoCloud meta-data of in.VM. The instance ID names the
// build, so a rebuilt VM runs cloud-init's first boot again.
func MetaData(in SeedInput) ([]byte, error) {
	if _, err := VMUUID(in.VM.Name); err != nil {
		return nil, err
	}
	if err := CheckBuildID(in.BuildID); err != nil {
		return nil, err
	}
	return writeJSON("", map[string]string{
		"instance-id":    DomainName(in.VM.Name) + "-" + in.BuildID,
		"local-hostname": in.VM.Name,
	})
}
