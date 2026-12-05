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
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
)

// The Debian 13 cloud image that every lab VM starts from. The SHA512 is
// from SHA512SUMS in the same directory, which is not signed.
const (
	BaseImageName   = "debian-13-genericcloud-amd64-20261130-2678.qcow2"
	BaseImageURL    = "https://cloud.debian.org/images/cloud/trixie/20261130-2678/" + BaseImageName
	BaseImageSHA512 = "f5bb8e84eb2b99de53f38b2cfaad68364bdcebace3007235c367678f03b628d1" +
		"8b09fc20ee214c25c85a6f3e6eb4cdb68fce9978337e8939ca1f35d76ecf8407"
)

// FileSHA512 returns the hex SHA-512 of the file at path.
func FileSHA512(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// NormalizeCmdline strips leading and trailing spaces, tabs and newlines
// from a kernel command line, such as /proc/cmdline, and keeps the rest.
func NormalizeCmdline(s string) string {
	return strings.Trim(s, " \t\n")
}
