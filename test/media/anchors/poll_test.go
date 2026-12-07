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

package anchors_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/anchors"
)

func TestParsePoll(t *testing.T) {
	in := "1000 1010 -1\n" +
		"5000 5010 0\n" +
		"10000 10020 3884\n"
	got, err := anchors.ParsePoll(strings.NewReader(in))
	if err != nil {
		t.Fatal(err)
	}
	want := []anchors.Read{
		{Start: 1000, End: 1010, Size: -1},
		{Start: 5000, End: 5010, Size: 0},
		{Start: 10000, End: 10020, Size: 3884},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// parseErr checks that ParsePoll rejects in with an error naming line.
func parseErr(t *testing.T, in, line string) {
	t.Helper()
	got, err := anchors.ParsePoll(strings.NewReader(in))
	if err == nil {
		t.Fatalf("got %v and no error", got)
	}
	if !strings.Contains(err.Error(), line) {
		t.Errorf("error %q does not name %q", err, line)
	}
}

func TestParsePollBadTail(t *testing.T) {
	for name, in := range map[string]string{
		"two fields": "1000 1010 -1\n5000 5010\n",
		// A size cut short looks whole without the newline.
		"no newline": "1000 1010 -1\n5000 5010 38",
	} {
		t.Run(name, func(t *testing.T) { parseErr(t, in, "line 2") })
	}
}

func TestParsePollOrder(t *testing.T) {
	parseErr(t, "5000 5010 -1\n4999 5020 -1\n", "line 2")
}

func TestParsePollShrinks(t *testing.T) {
	// pjsua only appends to the recording.
	for name, in := range map[string]string{
		"smaller": "1000 1010 3884\n5000 5010 3564\n",
		"gone":    "1000 1010 44\n5000 5010 -1\n",
	} {
		t.Run(name, func(t *testing.T) { parseErr(t, in, "line 2") })
	}
}

func TestParsePollEndBeforeStart(t *testing.T) {
	parseErr(t, "1000 1010 -1\n5000 4999 -1\n", "line 2")
}

func TestParsePollMalformed(t *testing.T) {
	for name, in := range map[string]string{
		"four fields":   "1000 1010 -1 7\n",
		"not a number":  "1000 1010 x\n",
		"double space":  "1000  1010 -1\n",
		"size below -1": "1000 1010 -2\n",
	} {
		t.Run(name, func(t *testing.T) { parseErr(t, in, "line 1") })
	}
}
