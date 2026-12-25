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

// Command g0run runs the G0a media smoke call on rootless podman and
// measures the NG requests of a finished one; see package cli. g0run lab
// m01 runs M01 on the lab, g0run lab variant an item of the G0b
// baseline, g0run lab-pair a call there whose callee goes on sending,
// g0run suite runs a G0 baseline suite, g0run judge judges one G0a or G0b
// run, g0run calibrate makes a candidate oracle from a calibration suite,
// g0run faults injects G3's faults on the lab bridge, g0run fence fences a
// lab worker and records it, and g0run apiserver stops and starts the API
// server on cp. g0run vad runs the G0a call with VAD on, g0run send-gaps
// measures the gaps between each sender's packets to relay-1 in a G0a or
// lab-pair run, and g0run reuse runs calls on relay-1 until one gets a
// port that an earlier call's sender still sends to.
package main

import (
	"io"
	"os"

	"github.com/thc1006/dra-voip/test/media/g0a/cli"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "lab" {
		return labMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "lab-pair" {
		return labPairMain(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "calibrate" {
		return calibrateMain(args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "apiserver" {
		return apiServerMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "fence" {
		return fenceMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "faults" {
		return faultsMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "suite" {
		return suiteMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "send-gaps" {
		return sendGapsMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "vad" {
		return vadMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "reuse" {
		return reuseMain(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "judge" {
		return judgeMain(args[1:], stdout, stderr)
	}
	return cli.Run(args, stdout, stderr)
}
