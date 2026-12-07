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

package anchors

const (
	headerBytes = 44
	// batchBytes is what the recorder writes when its buffer overflows: 12
	// callbacks of 20 ms, 160 mono 16-bit samples each.
	batchBytes = 3840
	blockAlign = 2
)

// Anchor is a size change to a whole number of batches. The batch was written
// after Prev's stat and before At's.
type Anchor struct {
	// Index is At's position in the polls.
	Index    int
	Prev, At Read
	// Frames is the number of frames in the file at At.
	Frames int64
}

// Excluded is a size change to a whole number of batches that is not an
// ordinary anchor.
type Excluded struct {
	Anchor
	Why string
}

// Result is what Find makes of one recording's polls.
type Result struct {
	Ordinary []Anchor
	Excluded []Excluded
	// Void, if set, is why the recording's timing cannot be judged.
	Void string
}

// whole reports whether size holds the header and at least one whole batch.
func whole(size int64) bool {
	return size >= headerBytes+batchBytes && (size-headerBytes)%batchBytes == 0
}

// Find returns the anchors in reads, one recording's polls. An ordinary
// anchor is a batch written when the recorder's buffer overflowed, in a
// bridge tick. The first poll has no earlier poll to bound the write, so it is
// never an anchor. The last size change is the close's flush, outside the
// ticks, and so is any change whose Prev starts after disconnect, the ns of
// the recorder's disconnect log line, or 0 if unknown.
func Find(reads []Read, disconnect int64) Result {
	last := 0
	for i := 1; i < len(reads); i++ {
		if reads[i].Size != reads[i-1].Size {
			last = i
		}
	}
	var r Result
	for i := 1; i < len(reads); i++ {
		if reads[i].Size == reads[i-1].Size || !whole(reads[i].Size) {
			continue
		}
		a := Anchor{Index: i, Prev: reads[i-1], At: reads[i], Frames: (reads[i].Size - headerBytes) / blockAlign}
		switch {
		case i == last:
			r.Excluded = append(r.Excluded, Excluded{a, "last size change (close flush)"})
		case disconnect > 0 && a.Prev.Start > disconnect:
			r.Excluded = append(r.Excluded, Excluded{a, "after recorder disconnect"})
		default:
			r.Ordinary = append(r.Ordinary, a)
		}
	}
	if len(r.Ordinary) == 0 {
		r.Void = "no anchor"
	}
	// A poll can catch a batch half written. Two in a row between anchors
	// leave a write that no anchor bounds.
	for k := 1; k < len(r.Ordinary) && r.Void == ""; k++ {
		mid := 0
		for _, rd := range reads[r.Ordinary[k-1].Index+1 : r.Ordinary[k].Index] {
			if whole(rd.Size) {
				mid = 0
				continue
			}
			if mid++; mid == 2 {
				r.Void = "two mid-batch reads between anchors"
				break
			}
		}
	}
	return r
}
