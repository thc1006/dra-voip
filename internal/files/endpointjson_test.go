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

package files

import (
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// labA1 is the block of the vector lab-a-1.
func labA1(t *testing.T) endpoint.Block {
	t.Helper()
	b, err := endpoint.ParseBlock(endpoint.RawBlock{
		Realm: "lab", LocalIP: "10.77.0.11", AdvertisedIP: "10.77.0.11",
		MediaFirst: 20000, MediaLast: 20255,
		GateIngress:   endpoint.RawListener{Transport: "UDP", BindIP: "10.77.0.11", Port: 25001},
		RelayBackend:  endpoint.RawListener{Transport: "TCP", BindIP: "127.0.0.1", Port: 26001},
		KamailioSetID: 1, Authority: "dra",
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const labA1JSON = `{"advertisedIP":"10.77.0.11","authority":"dra","claimUID":"` + testUID + `",` +
	`"deviceName":"ep-0cb72c033ccec166614dd336",` +
	`"gateIngress":{"bindIP":"10.77.0.11","port":25001,"transport":"UDP"},` +
	`"kamailioSetID":1,"localIP":"10.77.0.11","mediaFirst":20000,"mediaLast":20255,"realm":"lab",` +
	`"relayBackend":{"bindIP":"127.0.0.1","port":26001,"transport":"TCP"},"schemaVersion":1}` + "\n"

func TestEndpointJSONBytes(t *testing.T) {
	b, err := EndpointJSON(testUID, labA1(t))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != labA1JSON {
		t.Errorf("endpoint.json\n%s\nwant\n%s", b, labA1JSON)
	}
	if _, err := EndpointJSON("../x", labA1(t)); err == nil {
		t.Error("EndpointJSON accepted a bad UID")
	}
}

func TestEndpointJSONStable(t *testing.T) {
	first, err := EndpointJSON(testUID, labA1(t))
	if err != nil {
		t.Fatal(err)
	}
	second, err := EndpointJSON(testUID, labA1(t))
	if err != nil || string(first) != string(second) {
		t.Errorf("second encoding %q, %v; want %q", second, err, first)
	}
	e, err := DecodeEndpointJSON(first[:len(first)-1])
	if err != nil {
		t.Fatal(err)
	}
	if e.ClaimUID != testUID || e.DeviceName != "ep-0cb72c033ccec166614dd336" || e.GateIngress.Port != 25001 {
		t.Errorf("decoded %+v", e)
	}
}

func TestDecodeEndpointStrict(t *testing.T) {
	good := strings.TrimSuffix(labA1JSON, "\n")
	for name, in := range map[string]string{
		"schemaVersion":   strings.Replace(good, `"schemaVersion":1`, `"schemaVersion":2`, 1),
		"extra field":     strings.Replace(good, `"realm":"lab"`, `"realm":"lab","x":1`, 1),
		"repeated key":    strings.Replace(good, `"realm":"lab"`, `"realm":"lab","realm":"lab"`, 1),
		"key case":        strings.Replace(good, `"claimUID"`, `"claimUid"`, 1),
		"not UTF-8":       strings.Replace(good, `"realm":"lab"`, "\"realm\":\"la\xffb\"", 1),
		"trailing value":  good + " {}",
		"device name":     strings.Replace(good, "ep-0cb7", "ep-1cb7", 1),
		"claim UID":       strings.Replace(good, testUID, strings.ToUpper(testUID), 1),
		"IP spelling":     strings.Replace(good, `"advertisedIP":"10.77.0.11"`, `"advertisedIP":"10.77.0.011"`, 1),
		"lower transport": strings.Replace(good, `"transport":"UDP"`, `"transport":"udp"`, 1),
	} {
		if in == good {
			t.Fatalf("%s: the input did not change", name)
		}
		if _, err := DecodeEndpointJSON([]byte(in)); err == nil {
			t.Errorf("%s: decoded", name)
		}
	}
}
