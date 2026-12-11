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

package binrpc

import (
	"bytes"
	"reflect"
	"testing"
)

// FuzzReply reads a message as Call does. Its seeds in testdata include
// replies and faults of Kamailio 6.1.6.
func FuzzReply(f *testing.F) {
	f.Fuzz(func(t *testing.T, msg []byte) {
		r := bytes.NewReader(msg)
		typ, n, cookie, err := readHeader(r)
		if err != nil {
			return
		}
		h := appendHeader(nil, typ, n, cookie)
		if typ2, n2, cookie2, err := readHeader(bytes.NewReader(h)); err != nil || typ2 != typ || n2 != n || cookie2 != cookie {
			t.Errorf("header %d, %d, %#x written as % x reads as %d, %d, %#x, %v", typ, n, cookie, h, typ2, n2, cookie2, err)
		}
		body := msg[len(msg)-r.Len():]
		if int(n) > len(body) {
			return
		}
		vals, err := decodeBody(body[:n])
		if err != nil {
			return
		}
		var b []byte
		for _, v := range vals {
			b = appendValue(b, v)
		}
		if got, err := decodeBody(b); err != nil || !reflect.DeepEqual(got, vals) {
			t.Errorf("% x decodes as %+v, written as % x decodes as %+v, %v", body[:n], vals, b, got, err)
		}
	})
}
