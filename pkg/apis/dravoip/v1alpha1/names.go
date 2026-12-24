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

package v1alpha1

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
)

// RelayEpochName returns re- and the first 40 hex digits of the SHA-256 of
// node, block and epoch joined by 0x00 bytes, or all 64 if long.
func RelayEpochName(node, block, epoch string, long bool) string {
	return hashedName("re-", node, block, epoch, long)
}

func hashedName(prefix, node, block, id string, long bool) string {
	sum := sha256.Sum256([]byte(node + "\x00" + block + "\x00" + id))
	h := hex.EncodeToString(sum[:])
	if !long {
		h = h[:40]
	}
	return prefix + h
}

// BlockQuarantineName is RelayEpochName with bq- and an event ID.
func BlockQuarantineName(node, block, eventID string, long bool) string {
	return hashedName("bq-", node, block, eventID, long)
}

// HolderReleaseName is the short RelayEpochName with hr- and a claim UID.
func HolderReleaseName(node, block, claimUID string) string {
	return hashedName("hr-", node, block, claimUID, false)
}

// RelayDrainName is the short RelayEpochName with rd- and a relay Pod's
// namespace, name and UID, or a node and two empty strings.
func RelayDrainName(t DrainTarget) string {
	if t.Node != "" {
		return hashedName("rd-", t.Node, "", "", false)
	}
	return hashedName("rd-", t.Relay.Namespace, t.Relay.Name, t.Relay.UID, false)
}

// SetAuthorityName returns the name of the SetAuthority of set id.
func SetAuthorityName(id int32) string {
	return "set-" + strconv.Itoa(int(id))
}
