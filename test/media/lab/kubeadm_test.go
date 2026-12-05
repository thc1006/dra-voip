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
	"regexp"
	"testing"
)

func TestNewBootstrapToken(t *testing.T) {
	src := bytes.Repeat([]byte{0, 35, 36, 251, 252, 255, 7}, 10)
	a, err := NewBootstrapToken(bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewBootstrapToken(bytes.NewReader(src))
	if !regexp.MustCompile(`^[a-z0-9]{6}\.[a-z0-9]{16}$`).MatchString(a) || a != b {
		t.Errorf("tokens %q and %q", a, b)
	}
	if _, err := NewBootstrapToken(bytes.NewReader(src[:10])); err == nil {
		t.Error("a short random source did not fail")
	}
	// Bytes 252 to 255 would make the first four characters likelier.
	var skewed []byte
	for i := range 22 {
		skewed = append(skewed, 252, 253, 254, 255, byte(i))
	}
	if tok, err := NewBootstrapToken(bytes.NewReader(skewed)); err != nil || tok != "abcdef.ghijklmnopqrstuv" {
		t.Errorf("token from bytes 252 to 255 and 0 to 21 = %q, %v; want abcdef.ghijklmnopqrstuv", tok, err)
	}
}
