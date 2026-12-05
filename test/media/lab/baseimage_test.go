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
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestBaseImagePin(t *testing.T) {
	if !strings.HasSuffix(BaseImageURL, "/"+BaseImageName) || !strings.HasPrefix(BaseImageURL, "https://") {
		t.Errorf("URL %s, name %s", BaseImageURL, BaseImageName)
	}
	if !regexp.MustCompile(`^[0-9a-f]{128}$`).MatchString(BaseImageSHA512) {
		t.Errorf("SHA512 %q is not 128 lowercase hex digits", BaseImageSHA512)
	}
}

func TestFileSHA512(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	data := []byte("lab base image\n")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(data)
	if got, err := FileSHA512(p); err != nil || got != hex.EncodeToString(sum[:]) {
		t.Errorf("FileSHA512 = %q, %v; want %x", got, err, sum)
	}
	if _, err := FileSHA512(p + "-missing"); err == nil {
		t.Error("FileSHA512 of a missing file did not fail")
	}
}

func TestNormalizeCmdline(t *testing.T) {
	for in, want := range map[string]string{
		"root=PARTUUID=x ro console=ttyS0\n": "root=PARTUUID=x ro console=ttyS0",
		" \t root=x  ro\tquiet \t\n\n":       "root=x  ro\tquiet",
		"root=x":                             "root=x",
		" \n\t":                              "",
	} {
		if got := NormalizeCmdline(in); got != want {
			t.Errorf("NormalizeCmdline(%q) = %q, want %q", in, got, want)
		}
	}
}
