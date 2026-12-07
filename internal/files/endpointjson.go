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
	"encoding/json"
	"fmt"
	"os"

	"github.com/thc1006/dra-voip/pkg/endpoint"
)

// EndpointName is the file in a claim's config directory, mode
// EndpointMode, that tells the relay its block.
const (
	EndpointName               = "endpoint.json"
	EndpointMode   os.FileMode = 0o644
	EndpointSchema             = 1
)

// Endpoint is endpoint.json. Its fields are in key order, so that the
// encoding has sorted keys.
type Endpoint struct {
	AdvertisedIP  string           `json:"advertisedIP"`
	Authority     string           `json:"authority"`
	ClaimUID      string           `json:"claimUID"`
	DeviceName    string           `json:"deviceName"`
	GateIngress   EndpointListener `json:"gateIngress"`
	KamailioSetID int64            `json:"kamailioSetID"`
	LocalIP       string           `json:"localIP"`
	MediaFirst    int64            `json:"mediaFirst"`
	MediaLast     int64            `json:"mediaLast"`
	Realm         string           `json:"realm"`
	RelayBackend  EndpointListener `json:"relayBackend"`
	SchemaVersion int64            `json:"schemaVersion"`
}

// EndpointListener is a listener in endpoint.json.
type EndpointListener struct {
	BindIP    string `json:"bindIP"`
	Port      int64  `json:"port"`
	Transport string `json:"transport"`
}

// EndpointJSON returns uid's endpoint.json for block b: compact, keys
// sorted, ending in a newline, and checked by DecodeEndpointJSON.
func EndpointJSON(uid string, b endpoint.Block) ([]byte, error) {
	e := Endpoint{
		AdvertisedIP:  b.AdvertisedIP.String(),
		Authority:     string(b.Authority),
		ClaimUID:      uid,
		DeviceName:    endpoint.DeviceName(b),
		GateIngress:   EndpointListener{b.GateIngress.BindIP.String(), int64(b.GateIngress.Port), b.GateIngress.Transport},
		KamailioSetID: int64(b.KamailioSetID),
		LocalIP:       b.LocalIP.String(),
		MediaFirst:    int64(b.MediaFirst),
		MediaLast:     int64(b.MediaLast),
		Realm:         b.Realm,
		RelayBackend:  EndpointListener{b.RelayBackend.BindIP.String(), int64(b.RelayBackend.Port), b.RelayBackend.Transport},
		SchemaVersion: EndpointSchema,
	}
	out, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeEndpointJSON(out); err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// DecodeEndpointJSON decodes endpoint.json strictly, without its final
// newline, and checks the fields as the node does before it publishes a
// block, the device name against them and the claim UID.
func DecodeEndpointJSON(b []byte) (Endpoint, error) {
	var e Endpoint
	if err := DecodeStrict(b, &e); err != nil {
		return Endpoint{}, fmt.Errorf("%s: %w", EndpointName, err)
	}
	if e.SchemaVersion != EndpointSchema {
		return Endpoint{}, fmt.Errorf("%s: unknown schemaVersion %d", EndpointName, e.SchemaVersion)
	}
	block, err := endpoint.ParseBlock(endpoint.RawBlock{
		Realm: e.Realm, LocalIP: e.LocalIP, AdvertisedIP: e.AdvertisedIP,
		MediaFirst: e.MediaFirst, MediaLast: e.MediaLast,
		GateIngress:   endpoint.RawListener{Transport: e.GateIngress.Transport, BindIP: e.GateIngress.BindIP, Port: e.GateIngress.Port},
		RelayBackend:  endpoint.RawListener{Transport: e.RelayBackend.Transport, BindIP: e.RelayBackend.BindIP, Port: e.RelayBackend.Port},
		KamailioSetID: e.KamailioSetID, Authority: e.Authority,
	})
	if err == nil {
		err = endpoint.CheckName(e.DeviceName, block)
	}
	if err == nil {
		err = ValidUID(e.ClaimUID)
	}
	if err != nil {
		return Endpoint{}, fmt.Errorf("%s: %w", EndpointName, err)
	}
	return e, nil
}
