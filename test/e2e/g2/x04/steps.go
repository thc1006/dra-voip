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

// Package x04 runs and judges X04, the handover of a block on one address
// from a relay of one namespace to a relay of another, and M12, which
// sends the first relay's NG requests again after the handover.
package x04

import (
	"fmt"
	"slices"
	"strconv"
)

// rows returns the steps "from" to "to" of X04's main variant.
func rows(from, to int) []string {
	var s []string
	for i := from; i <= to; i++ {
		s = append(s, strconv.Itoa(i))
	}
	return s
}

// Steps returns the steps of variant in the order a run takes them. A
// number is a row of X04's main variant; refuse is C' made with its
// allocation written, confirm-refused waits for C' to confirm its start,
// forge sends the stale RTP, quarantine waits for the block's quarantine,
// observe watches C stay Pending, and replay is M12's.
func Steps(variant string) ([]string, error) {
	switch variant {
	case "main":
		return rows(0, 20), nil
	case "restart-before-drain":
		return slices.Concat(rows(0, 4), rows(7, 9), rows(5, 6), rows(10, 20)), nil
	case "refuse":
		return slices.Concat(rows(0, 3), []string{"refuse"}, rows(5, 14), []string{"confirm-refused", "20"}), nil
	case "stale-sender":
		return slices.Concat(rows(0, 10), []string{"forge"}, rows(11, 12), []string{"quarantine", "observe", "20"}), nil
	case "replay":
		return slices.Concat(rows(0, 5), rows(10, 19), []string{"replay", "20"}), nil
	}
	return nil, fmt.Errorf("no variant %q", variant)
}
