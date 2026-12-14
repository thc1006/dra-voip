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

package relay

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/internal/files"
	"github.com/thc1006/dra-voip/pkg/endpoint"
)

const claimUID = "4f9b2c1e-7a3d-4e5f-9b8c-1d2e3f4a5b6c"

// nodeEndpoint is the node's endpoint.json for a block on ip.
func nodeEndpoint(tb testing.TB, ip, authority string) []byte {
	b, err := endpoint.ParseBlock(endpoint.RawBlock{Realm: "lab", LocalIP: ip, AdvertisedIP: ip, MediaFirst: 20000, MediaLast: 20255,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: ip, Port: 25001},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
		KamailioSetID: 1, Authority: authority})
	if err != nil {
		tb.Fatal(err)
	}
	j, err := files.EndpointJSON(claimUID, b)
	if err != nil {
		tb.Fatal(err)
	}
	return j
}

func writeEndpoint(t *testing.T, data string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, files.EndpointName)
	if err := os.WriteFile(p, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

// otherAuthority is the authority this build refuses.
var otherAuthority = map[endpoint.Authority]endpoint.Authority{endpoint.AuthorityDRA: endpoint.AuthorityBaseline,
	endpoint.AuthorityBaseline: endpoint.AuthorityDRA}[endpoint.BuildAuthority]

func TestReadEndpoint(t *testing.T) {
	good := string(nodeEndpoint(t, "10.77.0.11", string(endpoint.BuildAuthority)))
	e, err := ReadEndpoint(writeEndpoint(t, good, 0o644))
	if err != nil || e.ClaimUID != claimUID || e.GateIngress.Port != 25001 {
		t.Fatalf("%+v, %v", e, err)
	}
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(writeEndpoint(t, good, 0o644), files.EndpointName), filepath.Join(link, files.EndpointName)); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadEndpoint(link); err == nil {
		t.Error("read endpoint.json through a link")
	}
	for name, tc := range map[string]struct {
		data string
		mode os.FileMode
		want string
	}{
		"mode":         {good, 0o600, "has mode -rw-------"},
		"newline":      {strings.TrimSuffix(good, "\n"), 0o644, "does not end in a newline"},
		"version":      {strings.Replace(good, `"schemaVersion":1`, `"schemaVersion":2`, 1), 0o644, "unknown schemaVersion 2"},
		"name":         {strings.Replace(good, "26001", "26002", 1), 0o644, "is not the block's name"},
		"unknown key":  {strings.Replace(good, `{"advertisedIP"`, `{"extra":1,"advertisedIP"`, 1), 0o644, "extra"},
		"two lines":    {good + good, 0o644, "endpoint.json"},
		"authority":    {string(nodeEndpoint(t, "10.77.0.11", string(otherAuthority))), 0o644, `authority "` + string(otherAuthority) + `"`},
		"another case": {strings.Replace(good, `"realm"`, `"Realm"`, 1), 0o644, "endpoint.json"},
	} {
		if _, err := ReadEndpoint(writeEndpoint(t, tc.data, tc.mode)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
	if _, err := ReadEndpoint(t.TempDir()); err == nil {
		t.Error("read a missing endpoint.json")
	}
}

func FuzzReadEndpoint(f *testing.F) {
	f.Add(nodeEndpoint(f, "10.77.0.11", string(endpoint.BuildAuthority)))
	f.Fuzz(func(t *testing.T, data []byte) {
		dir := writeEndpoint(t, string(data), 0o644)
		e, err := ReadEndpoint(dir)
		if err != nil {
			return
		}
		if again, err := files.DecodeEndpointJSON(data[:len(data)-1]); err != nil || again != e {
			t.Errorf("read %+v, decoded again %+v, %v", e, again, err)
		}
	})
}
