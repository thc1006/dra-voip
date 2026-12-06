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

// Package playfile builds the play files of the G0 media tests: a test
// tone with a seeded time marker at the start of every second.
package playfile

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"
)

const (
	// MarkerSamples is a marker's length, 20 ms at 8 kHz.
	MarkerSamples = 160
	// PeriodSamples is one second at 8 kHz, from one marker to the next.
	PeriodSamples = 8000
	// Generator names the mapping of MarkerSeed and Marker; a change to
	// the mapping needs a new name.
	Generator = "sha256-pcg-mod-v1"
)

// MarkerSeed returns the first 8 bytes, big-endian, of
// sha256("dra-voip marker v1\x00" + ua + "\x00" + second in decimal).
func MarkerSeed(ua string, second int) uint64 {
	h := sha256.Sum256([]byte("dra-voip marker v1\x00" + ua + "\x00" + strconv.Itoa(second)))
	return binary.BigEndian.Uint64(h[:8])
}

// Marker returns ua's marker at second: MarkerSamples values uniform from
// -amplitude to amplitude. It panics unless amplitude is from 1 to 32767.
func Marker(ua string, second, amplitude int) []int16 {
	if amplitude < 1 || amplitude > math.MaxInt16 {
		panic(fmt.Sprintf("playfile: marker amplitude %d is not from 1 to 32767", amplitude))
	}
	seed := MarkerSeed(ua, second)
	// Only Uint64, whose output Go fixes for a seed; changing the mapping
	// needs a new Generator.
	pcg := rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)
	n := uint64(2*amplitude + 1)
	out := make([]int16, MarkerSamples)
	for i := range out {
		out[i] = int16(int64(pcg.Uint64()%n) - int64(amplitude))
	}
	return out
}
