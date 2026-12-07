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
	"bytes"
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

// canonicalKeys are the keys of the lines after SchemaLine, in order.
var canonicalKeys = []string{"realm", "localIP", "advertisedIP", "media", "gateIngress", "relayBackend", "kamailioSetID", "authority"}

// ParseCanonical returns the block whose canonical bytes are def, as a
// node stored them. The fields go through ParseBlock, and def must be the
// very bytes CanonicalBytes gives for the result.
func ParseCanonical(def []byte) (Block, error) {
	lines := strings.Split(string(def), "\n")
	if len(lines) != len(canonicalKeys)+2 {
		return Block{}, fmt.Errorf("not the nine lines of %s", SchemaLine)
	}
	v := map[string]string{}
	for i, k := range canonicalKeys {
		val, ok := strings.CutPrefix(lines[i+1], k+"=")
		if !ok {
			return Block{}, fmt.Errorf("line %d is not %s=", i+2, k)
		}
		v[k] = val
	}
	first, last, _ := strings.Cut(strings.TrimPrefix(v["media"], "udp:"), "-")
	r := RawBlock{
		Realm: v["realm"], LocalIP: v["localIP"], AdvertisedIP: v["advertisedIP"],
		MediaFirst: number(first), MediaLast: number(last),
		GateIngress: rawListener(v["gateIngress"]), RelayBackend: rawListener(v["relayBackend"]),
		KamailioSetID: number(v["kamailioSetID"]), Authority: v["authority"],
	}
	b, err := ParseBlock(r)
	if err != nil {
		return Block{}, err
	}
	if !bytes.Equal(CanonicalBytes(b), def) {
		return Block{}, fmt.Errorf("%q is not in canonical form", def)
	}
	return b, nil
}

// number is -1 for anything but a decimal: ParseBlock refuses it.
func number(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return -1
	}
	return n
}

// rawListener splits "<transport>:<IPv4>:<port>"; the round trip in
// ParseCanonical catches any other spelling.
func rawListener(s string) RawListener {
	transport, rest, _ := strings.Cut(s, ":")
	ip, port, _ := strings.Cut(rest, ":")
	return RawListener{Transport: strings.ToUpper(transport), BindIP: ip, Port: number(port)}
}
