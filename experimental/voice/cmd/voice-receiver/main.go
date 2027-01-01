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

// Command voice-receiver grades a recording of a call with voice-gateway
// -two-tones by a plan of what should be heard when. It exits with 0 for PASS,
// 1 for FAIL and 2 for INCONCLUSIVE or an error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/thc1006/dra-voip/experimental/voice/receiver"
)

func run(planPath, wavPath string, out io.Writer) (code int, err error) {
	r, err := receiver.Grade(planPath, wavPath)
	if err != nil {
		return 2, err
	}
	e := json.NewEncoder(out)
	e.SetIndent("", "  ")
	return map[string]int{receiver.Pass: 0, receiver.Fail: 1, receiver.Inconclusive: 2}[r.Verdict], e.Encode(r)
}

func main() {
	planPath := flag.String("plan", "", "JSON file with the turns to expect")
	wavPath := flag.String("wav", "", "recording of the call, 8 kHz mono PCM16")
	flag.Parse()
	if flag.NArg() != 0 || *planPath == "" || *wavPath == "" {
		flag.Usage()
		os.Exit(2)
	}
	code, err := run(*planPath, *wavPath, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 2
	}
	os.Exit(code)
}
