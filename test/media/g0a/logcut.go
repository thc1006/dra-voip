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

package g0a

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// kubeletError is how kubelet says that it could not read a log, or the
// rest of one. It can have answered 200 by then (v1.38.0 only once it has
// found the container), so kubectl logs prints the error like the log,
// without a newline, and exits 0. The log of the next container then
// follows on the same line. The texts are those of
// GetContainerLogs in pkg/kubelet/kuberuntime and ReadLogs in
// k8s.io/cri-client/pkg/logs, in Kubernetes v1.37.4 and v1.38.0. Those of
// logs -f alone are left out: they come last, where the newline is missing.
var kubeletError = regexp.MustCompile(`unable to retrieve container logs for |container status is nil|` +
	`failed to (?:try resolving symlinks in path|resolve log path|open log file|tail -?\d+ lines of log file|` +
	`seek \d+ in log file|read log file|get parse function: unsupported log format:) "`)

// ErrKubelet is in the error of LogCut for such an error.
var ErrKubelet = errors.New("kubelet did not read all of the log")

// LogCut returns an error unless log, what kubectl logs printed, can be
// all of a container's log: it is empty, has an error of kubelet, or its
// last line is not whole.
func LogCut(log []byte) error {
	for text := range strings.Lines(string(log)) {
		if kubeletError.MatchString(text) {
			return fmt.Errorf("%w: %q", ErrKubelet, text)
		}
		if !strings.HasSuffix(text, "\n") {
			return fmt.Errorf("the log ends in %q without a newline", text)
		}
	}
	if len(log) == 0 {
		return errors.New("the log is empty")
	}
	return nil
}
