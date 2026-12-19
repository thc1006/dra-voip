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

package sipua

import (
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/sipmsg"
)

func TestOfferVersion(t *testing.T) {
	s := &sdpSession{ip: "10.77.0.21", id: "42"}
	var last string
	for i, tc := range []struct {
		media []sdpMedia
		dir   string
		lines []string
	}{
		{[]sdpMedia{{"audio", 4000, []int{0, 101}, ""}}, "sendrecv", []string{"m=audio 4000 RTP/AVP 0 101\r\na=rtpmap:0 PCMU/8000\r\na=rtpmap:101 telephone-event/8000\r\n"}},
		{[]sdpMedia{{"audio", 4000, []int{0}, "sendonly"}}, "sendonly", []string{"a=rtpmap:0 PCMU/8000\r\na=sendonly\r\n"}},
		{[]sdpMedia{{"audio", 4000, []int{8}, ""}, {"video", 4002, []int{96}, ""}}, "sendrecv",
			[]string{"m=audio 4000 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\nm=video 4002 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n"}},
	} {
		b, err := s.next(tc.media...)
		if err != nil {
			t.Fatal(err)
		}
		last = b
		got, err := sipmsg.ParseSDP([]byte(b))
		if err != nil || got.Version != uint64(i+1) || got.Audio == nil || got.Audio.Dir != tc.dir || got.ConnAddr.String() != "10.77.0.21" {
			t.Errorf("SDP %d = %+v, %v; want version %d, direction %s at 10.77.0.21:\n%s", i+1, got, err, i+1, tc.dir, b)
		}
		for _, l := range tc.lines {
			if !strings.Contains(b, l) {
				t.Errorf("SDP %d lacks %q:\n%s", i+1, l, b)
			}
		}
	}
	if b, err := s.next(sdpMedia{"audio", 4000, []int{8}, ""}, sdpMedia{"video", 4002, []int{96}, ""}); err != nil || b != last {
		t.Errorf("unchanged SDP = %v:\n%s\nwant the last one's bytes:\n%s", err, b, last)
	}
	if _, err := s.next(sdpMedia{"audio", 4000, []int{18}, ""}); err == nil {
		t.Error("an SDP with payload type 18 was built")
	}
}

func TestAnswerDir(t *testing.T) {
	for offer, want := range map[string]string{"sendrecv": "sendrecv", "sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"} {
		if got := answerDir(offer); got != want {
			t.Errorf("answerDir(%s) = %s, want %s", offer, got, want)
		}
	}
}
