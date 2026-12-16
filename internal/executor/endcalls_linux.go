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

package executor

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// An End is the executor's end of the calls of one tuple for request
// EndCalls of its SetAuthority, begun in Kamailio's incarnation
// Incarnation at Begun. Status is what it reports.
type End struct {
	ClaimUID    string                  `json:"claimUID"`
	Epoch       string                  `json:"epoch"`
	EndCalls    int64                   `json:"endCalls"`
	Incarnation string                  `json:"incarnation"`
	Begun       time.Time               `json:"begun"`
	Status      v1alpha1.EndCallsStatus `json:"status"`
}

// beginEnd begins the end of calls that s.EndCalls asks for, once: it
// records the request, then marks s's tuple in endc for the route, read
// back. It refuses the request of a candidate.
func (e *Executor) beginEnd(ctx context.Context, r *Record, s v1alpha1.SetAuthoritySpec) error {
	if s.EndCalls == 0 {
		return nil
	}
	end, ok := r.Ends[s.SetID]
	if !ok || end.ClaimUID != s.ClaimUID || end.Epoch != s.Epoch || end.EndCalls != s.EndCalls {
		end = End{ClaimUID: s.ClaimUID, Epoch: s.Epoch, EndCalls: s.EndCalls, Incarnation: r.Incarnation, Begun: time.Now(),
			Status: v1alpha1.EndCallsStatus{EndCalls: s.EndCalls, Epoch: s.Epoch, Result: "InProgress"}}
		if s.Candidate {
			end.Status.Result, end.Status.Reason = "Refused", "Candidate"
		}
		end.Status.Time = end.Begun.UTC().Format(time.RFC3339)
		if r.Ends == nil {
			r.Ends = map[int32]End{}
		}
		r.Ends[s.SetID] = end
		if err := e.save(*r); err != nil {
			return err
		}
	}
	if end.Status.Result != "InProgress" {
		return nil
	}
	// A string, as the request may not fit Kamailio's 32-bit ints.
	return e.writeKey(ctx, "endc", fmt.Sprintf("%d:%s:%s", s.SetID, s.ClaimUID, s.Epoch), strconv.FormatInt(s.EndCalls, 10))
}
