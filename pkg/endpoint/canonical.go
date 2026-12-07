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

package endpoint

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var namePattern = regexp.MustCompile(`^ep-[0-9a-f]{24}$`)

// CanonicalBytes returns the bytes that name a block: nine LF-terminated
// lines without blanks, IPs in canonical form, numbers in decimal. The driver
// name, the node and the retired flag are left out, so the name survives a
// driver rename, a transfer and retirement. b must be valid.
func CanonicalBytes(b Block) []byte {
	lines := []string{
		SchemaLine,
		"realm=" + b.Realm,
		"localIP=" + b.LocalIP.String(),
		"advertisedIP=" + b.AdvertisedIP.String(),
		"media=udp:" + port(b.MediaFirst) + "-" + port(b.MediaLast),
		"gateIngress=" + listener(b.GateIngress),
		"relayBackend=" + listener(b.RelayBackend),
		"kamailioSetID=" + strconv.FormatInt(int64(b.KamailioSetID), 10),
		"authority=" + string(b.Authority),
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

func port(p uint16) string { return strconv.Itoa(int(p)) }

func listener(l Listener) string {
	return strings.ToLower(l.Transport) + ":" + l.BindIP.String() + ":" + port(l.Port)
}

// DeviceName returns "ep-" and the first 24 hex digits of the SHA-256 of the
// block's canonical bytes.
func DeviceName(b Block) string { return NameOf(CanonicalBytes(b)) }

// NameOf is DeviceName for a block's stored canonical bytes.
func NameOf(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return "ep-" + hex.EncodeToString(sum[:12])
}

// IsDeviceName reports whether s has the form of a device name.
func IsDeviceName(s string) bool { return namePattern.MatchString(s) }

// CheckName returns a *FieldError for "name" unless given is b's device name.
func CheckName(given string, b Block) error {
	if !IsDeviceName(given) {
		return &FieldError{Field: "name", Reason: fmt.Sprintf("%q does not match %s", given, namePattern)}
	}
	if want := DeviceName(b); given != want {
		return &FieldError{Field: "name", Reason: fmt.Sprintf("%s is not the block's name %s", given, want)}
	}
	return nil
}
