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

package kube

import (
	"net/http"
	"time"
)

// ClockOffset returns how far the local clock is ahead of the server
// that sent the HTTP Date date in its response to a request sent at sent
// and answered at received. It is in whole seconds, as Date is, and off
// by up to a second plus half the round trip.
func ClockOffset(date string, sent, received time.Time) (time.Duration, error) {
	d, err := http.ParseTime(date)
	if err != nil {
		return 0, err
	}
	// The server's clock read between d and d+1s at some time between
	// sent and received.
	mid := sent.Add(received.Sub(sent) / 2)
	return mid.Sub(d.Add(time.Second / 2)).Round(time.Second), nil
}
