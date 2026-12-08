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

package state

// decoders gives each JSON kind a new value of its payload type.
var decoders = map[Kind]func() any{
	KindProductUUID: func() any { return new(productUUID) },
	KindMarker:      func() any { return new(Marker) },
	KindCounts:      func() any { return new(Counts) },
	KindGranted:     func() any { return new(grantedEntry) },
	KindRevoked:     func() any { return new(revokedEntry) },
	KindRetired:     func() any { return new(retiredEntry) },
	KindGen:         func() any { return new(Gen) },
	KindBlock:       func() any { return new(BlockRecord) },
	KindIntent:      func() any { return new(Intent) },
	KindEpoch:       func() any { return new(Epoch) },
	KindEvent:       func() any { return new(Event) },
	KindSync:        func() any { return new(Change) },
}

// OpenAny opens the value at key in the buckets of path and, for a JSON
// kind, decodes it into that kind's type with all of its checks, as a
// scan of the whole database reads each value. Binary and raw payloads
// are only opened.
func OpenAny(path [][]byte, key, value []byte) (Header, []byte, error) {
	h, payload, err := Open(path, key, value)
	if err != nil || h.Encoding != JSON {
		return h, payload, err
	}
	if err := openJSON(path, key, value, h.Kind, decoders[h.Kind]()); err != nil {
		return Header{}, nil, err
	}
	return h, payload, nil
}
