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

package analysis

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
)

// PacketsFile holds a run's verdict on each packet, one JSON object a line.
const PacketsFile = "packets.jsonl"

// Packet is a network column's verdict on one packet of a direction.
type Packet struct {
	Direction judge.Direction `json:"direction"`
	Column    string          `json:"column"`
	SSRC      uint32          `json:"ssrc"`
	Seq       uint16          `json:"seq"`
	Timestamp uint32          `json:"timestamp"`
	At        time.Time       `json:"at"`
	Up        time.Time       `json:"up"`
	Verdict   judge.Verdict   `json:"verdict"`
}

// Packets returns column's verdicts on direction d's packets.
func Packets(d judge.Direction, column string, vs []judge.PacketVerdict) []Packet {
	var out []Packet
	for _, v := range vs {
		out = append(out, Packet{d, column, v.SSRC, v.Seq, v.Timestamp, v.At, v.Up, v.Verdict})
	}
	return out
}

// WritePackets writes ps to dir's PacketsFile.
func WritePackets(dir string, ps []Packet) error {
	var b bytes.Buffer
	for _, p := range ps {
		line, err := json.Marshal(p)
		if err != nil {
			return err
		}
		b.Write(append(line, '\n'))
	}
	return os.WriteFile(filepath.Join(dir, PacketsFile), b.Bytes(), 0o644)
}

// ReadPackets reads dir's PacketsFile. Each line must be what
// WritePackets would write again byte for byte.
func ReadPackets(dir string) ([]Packet, error) {
	b, err := os.ReadFile(filepath.Join(dir, PacketsFile))
	if err != nil {
		return nil, err
	}
	var out []Packet
	n := 0
	for line := range strings.Lines(string(b)) {
		n++
		var p Packet
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", PacketsFile, n, err)
		}
		if again, _ := json.Marshal(p); string(again)+"\n" != line {
			return nil, fmt.Errorf("%s line %d: not as WritePackets writes it", PacketsFile, n)
		}
		out = append(out, p)
	}
	return out, nil
}
