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

package lab

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// NTPData is what chronyc ntpdata reports of the server a VM syncs to.
// The lab host serves from its local reference: stratum 10, root delay
// and dispersion 0.
type NTPData struct {
	Stratum                   int
	RootDelay, RootDispersion float64
	RefID                     string
}

// ParseNTPData reads the output of chronyc ntpdata for one source. Every
// field it returns must be there once: a missing root delay must not read
// as the 0 the gate wants.
func ParseNTPData(text string) (NTPData, error) {
	seen := map[string]string{}
	for l := range strings.Lines(text) {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if _, dup := seen[k]; dup {
			return NTPData{}, fmt.Errorf("ntpdata has %q twice", k)
		}
		seen[k] = strings.TrimSpace(v)
	}
	var d NTPData
	var err error
	field := func(k string) string {
		v, ok := seen[k]
		if !ok && err == nil {
			err = fmt.Errorf("ntpdata has no %q", k)
		}
		return v
	}
	seconds := func(k string) float64 {
		v := field(k)
		n, unit, _ := strings.Cut(v, " ")
		f, perr := strconv.ParseFloat(n, 64)
		if err == nil && (perr != nil || unit != "seconds" || math.IsNaN(f) || math.IsInf(f, 0)) {
			err = fmt.Errorf("ntpdata %s %q is not a number of seconds", k, v)
		}
		return f
	}
	s := field("Stratum")
	if d.Stratum, _ = strconv.Atoi(s); err == nil && strconv.Itoa(d.Stratum) != s {
		err = fmt.Errorf("ntpdata stratum %q is not a number", s)
	}
	d.RootDelay = seconds("Root delay")
	d.RootDispersion = seconds("Root dispersion")
	if f := strings.Fields(field("Reference ID")); len(f) > 0 {
		d.RefID = f[0]
	} else if err == nil {
		err = fmt.Errorf("ntpdata reference ID is empty")
	}
	if err != nil {
		return NTPData{}, err
	}
	return d, nil
}

// SelectedSource returns the source chronyd has selected, from chronyc -c
// sources: the line whose mode is ^ (server) or # (reference clock) and
// state * (selected). Two selected lines are output it cannot read, so
// false.
func SelectedSource(csv string) (string, bool) {
	var name string
	for l := range strings.Lines(csv) {
		f := strings.Split(strings.TrimSuffix(l, "\n"), ",")
		if len(f) < 3 || (f[0] != "^" && f[0] != "#") || f[1] != "*" {
			continue
		}
		if name != "" || f[2] == "" {
			return "", false
		}
		name = f[2]
	}
	return name, name != ""
}
