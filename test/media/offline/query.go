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

package offline

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/judge"
	"github.com/thc1006/dra-voip/test/media/rtp"
)

// errNoMedia is a reply whose media carry no codec, as for a call whose
// media never reached the relay.
var errNoMedia = errors.New("its media have no codec, as no media went through the relay")

// ParseQuery reads the bencoded reply to an NG query: the codec and flags
// of each media under each tag.
func ParseQuery(b []byte) (judge.Query, error) {
	v, n, err := DecodeBencode(b, 0)
	if err == nil && n != len(b) {
		err = errors.New("data after the reply")
	}
	if err != nil {
		return judge.Query{}, err
	}
	reply, _ := v.(map[string]any)
	tags, ok := reply["tags"].(map[string]any)
	if !ok {
		return judge.Query{}, errors.New("no tags in the reply")
	}
	var q judge.Query
	// Bencode sorts a dictionary by key; the map does not keep that order.
	for _, k := range slices.Sorted(maps.Keys(tags)) {
		t, _ := tags[k].(map[string]any)
		medias, _ := t["medias"].([]any)
		for _, m := range medias {
			md, _ := m.(map[string]any)
			codec, ok := md["codec"].(string)
			if !ok {
				return judge.Query{}, errNoMedia
			}
			var flags []string
			fl, _ := md["flags"].([]any)
			for _, f := range fl {
				s, _ := f.(string)
				flags = append(flags, s)
			}
			q.Medias = append(q.Medias, judge.QueryMedia{Codec: codec, Flags: flags})
		}
	}
	return q, nil
}

// DecodeBencode decodes the bencoded value at b[i:] into a string, an
// int64, a list or a map, and returns it with the index after it.
func DecodeBencode(b []byte, i int) (any, int, error) {
	if i >= len(b) {
		return nil, i, errors.New("bencode cut short")
	}
	switch c := b[i]; {
	case c == 'i':
		end := bytes.IndexByte(b[i:], 'e')
		if end < 0 {
			return nil, i, errors.New("bencode integer cut short")
		}
		n, err := strconv.ParseInt(string(b[i+1:i+end]), 10, 64)
		return n, i + end + 1, err
	case c == 'l' || c == 'd':
		var list []any
		dict := map[string]any{}
		for i++; i < len(b) && b[i] != 'e'; {
			var k, v any
			var err error
			if c == 'd' {
				if k, i, err = DecodeBencode(b, i); err != nil {
					return nil, i, err
				}
			}
			if v, i, err = DecodeBencode(b, i); err != nil {
				return nil, i, err
			}
			if c == 'l' {
				list = append(list, v)
				continue
			}
			key, ok := k.(string)
			if !ok {
				return nil, i, errors.New("bencode key is not a string")
			}
			dict[key] = v
		}
		if i >= len(b) {
			return nil, i, errors.New("bencode list cut short")
		}
		if c == 'd' {
			return dict, i + 1, nil
		}
		return list, i + 1, nil
	case c >= '0' && c <= '9':
		colon := bytes.IndexByte(b[i:], ':')
		if colon < 0 {
			return nil, i, errors.New("bencode string cut short")
		}
		n, err := strconv.Atoi(string(b[i : i+colon]))
		start := i + colon + 1
		if err != nil || n < 0 || n > len(b)-start {
			return nil, i, fmt.Errorf("bencode string length at %d", i)
		}
		return string(b[start : start+n]), start + n, nil
	}
	return nil, i, fmt.Errorf("bencode: unexpected %q at %d", b[i], i)
}

// queried judges, for the run in dir with a reply to an NG query of
// each call cs, that the relay did not transcode either direction of the
// call, with legs, as capture point point saw its RTP, groups, from when
// the query was sent. Without a call's reply, or with one that shows no
// media went through the relay, its judgments are void if need is set,
// and not made otherwise.
func queried(dir string, cs []judge.Direction, legs map[string]callLegs, groups []rtp.Leg, point string, need bool) []judge.Judgment {
	var out []judge.Judgment
	for _, c := range cs {
		l, ok := legs[c.CallID]
		if !ok {
			continue
		}
		file := g0a.QueryFile(c.From)
		b, err := os.ReadFile(filepath.Join(dir, file))
		missing := errors.Is(err, fs.ErrNotExist)
		if missing && !need {
			continue
		}
		var q judge.Query
		if missing {
			err = errors.New("missing")
		} else if err == nil {
			q, err = ParseQuery(b)
		}
		if errors.Is(err, errNoMedia) && !need {
			continue
		}
		q.At, _ = g0a.QuerySent(dir, c.CallID)
		back := judge.Direction{CallID: c.CallID, From: c.To, To: c.From}
		for _, d := range []struct {
			dir      judge.Direction
			up, down netip.AddrPort
		}{{c, l.RelayForCaller.RTP, l.Callee.RTP}, {back, l.RelayForCallee.RTP, l.Caller.RTP}} {
			j := judge.Transcoding(d.dir, groups, point, d.up, d.down, judge.PCMU, q, point, c.From+"-ng-query")
			if missing {
				j.Evidence = []string{point}
			}
			// A payload that differs past the relay fails without the reply.
			switch {
			case err != nil && j.Result == judge.Fail:
				j.Notes = append(j.Notes, file+": "+err.Error())
			case err != nil:
				j.Result, j.Reasons = judge.Void, []string{judge.ObservationNGQuery.Reason(file + ": " + err.Error())}
			}
			out = append(out, j)
		}
	}
	return out
}

// relayErrors returns the error counts in the totals of relay's reply to
// the query of c's call, and whether the reply has both.
func relayErrors(dir string, c judge.Direction, relay string) (analysis.RelayErrors, bool) {
	b, err := os.ReadFile(filepath.Join(dir, g0a.QueryFile(c.From)))
	if err != nil {
		return analysis.RelayErrors{}, false
	}
	v, n, err := DecodeBencode(b, 0)
	if err != nil || n != len(b) {
		return analysis.RelayErrors{}, false
	}
	reply, _ := v.(map[string]any)
	totals, _ := reply["totals"].(map[string]any)
	rtp, _ := totals["RTP"].(map[string]any)
	rtcp, _ := totals["RTCP"].(map[string]any)
	onRTP, ok := rtp["errors"].(int64)
	onRTCP, ok2 := rtcp["errors"].(int64)
	return analysis.RelayErrors{CallID: c.CallID, Relay: relay, RTP: onRTP, RTCP: onRTCP}, ok && ok2
}

// StreamErrors returns how many errors a relay's reply to a query in file
// counts for the stream on its port.
func StreamErrors(file string, port uint16) (int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	v, _, err := DecodeBencode(b, 0)
	if err != nil {
		return 0, err
	}
	reply, _ := v.(map[string]any)
	tags, _ := reply["tags"].(map[string]any)
	for _, tag := range tags {
		tg, _ := tag.(map[string]any)
		medias, _ := tg["medias"].([]any)
		for _, m := range medias {
			md, _ := m.(map[string]any)
			streams, _ := md["streams"].([]any)
			for _, s := range streams {
				st, _ := s.(map[string]any)
				stats, _ := st["stats"].(map[string]any)
				n, ok := stats["errors"].(int64)
				if ok && st["local port"] == int64(port) {
					return n, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("the relay's reply has no error count of port %d", port)
}
