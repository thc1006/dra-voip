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
	"fmt"
	"io"
)

// NewBootstrapToken returns a kubeadm bootstrap token,
// [a-z0-9]{6}.[a-z0-9]{16}, from the random bytes of r. Bytes of 252 and
// above are skipped, so every character is equally likely.
func NewBootstrapToken(r io.Reader) (string, error) {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	tok := make([]byte, 0, 23)
	var b [1]byte
	for len(tok) < 23 {
		if len(tok) == 6 {
			tok = append(tok, '.')
			continue
		}
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", fmt.Errorf("bootstrap token: %w", err)
		}
		if b[0] < 252 {
			tok = append(tok, chars[b[0]%36])
		}
	}
	return string(tok), nil
}
