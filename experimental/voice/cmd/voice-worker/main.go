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

// Command voice-worker answers a turn with the text it came with. It makes no
// outgoing connection and holds no credential.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/wire"
	"github.com/thc1006/dra-voip/test/media/g711"
)

const probeSamples = 16000

// probe codes two seconds of fixed 8 kHz samples to and from G.711 and
// returns their checksum.
func probe() uint64 {
	h := uint64(1)
	for i := range probeSamples {
		x := int16((i*71)%24001 - 12000)
		h = (h*131 + uint64(uint16(g711.DecodeULaw(g711.EncodeULaw(x))))) % 2147483647
	}
	return h
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// instance names this process from the first request on, so that a process
// restored from a snapshot taken before it still gets a name of its own.
func instance() http.HandlerFunc {
	var mu sync.Mutex
	var id string
	var requests int
	return func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if id == "" {
			var b [16]byte
			_, _ = rand.Read(b[:]) // never fails
			id = hex.EncodeToString(b[:])
		}
		requests++
		reply(w, map[string]any{"instance": id, "requests": requests})
	}
}

// evictions counts the signals that came, and those that a resume cleared.
type evictions struct{ seen, cleared atomic.Uint64 }

func (e *evictions) pending() bool { return e.seen.Load() != e.cleared.Load() }

// handler serves turns. It refuses one if an eviction is pending or comes
// before the whole turn is read. With eviction it also reports a pending one at
// /eviction, where a POST clears it.
func handler(eviction bool, e *evictions) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /readyz", func(http.ResponseWriter, *http.Request) {})
	m.HandleFunc("GET /instance", instance())
	m.HandleFunc("POST /turn", func(w http.ResponseWriter, r *http.Request) {
		before := e.seen.Load()
		if e.pending() {
			http.Error(w, "eviction pending", http.StatusServiceUnavailable)
			return
		}
		t, err := wire.Decode(r.Body)
		if err != nil {
			http.Error(w, "bad turn", http.StatusBadRequest)
			return
		}
		if e.seen.Load() != before {
			http.Error(w, "evicted during the turn", http.StatusServiceUnavailable)
			return
		}
		reply(w, t)
	})
	if !eviction {
		return m
	}
	m.HandleFunc("GET /eviction", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]bool{"evicted": e.pending()})
	})
	m.HandleFunc("POST /eviction", func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			http.Error(w, "the body must be empty", http.StatusBadRequest)
			return
		}
		e.cleared.Store(e.seen.Load())
		reply(w, map[string]bool{"evicted": false})
	})
	return m
}

// stream answers the turn on the first line of in, or with many the turn on
// each line.
func stream(in io.Reader, out io.Writer, many bool) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, wire.Limit+2)
	n := 0
	for sc.Scan() {
		t, err := wire.Decode(bytes.NewReader(sc.Bytes()))
		if err != nil {
			return err
		}
		if err := json.NewEncoder(out).Encode(t); err != nil {
			return err
		}
		if !many {
			return nil
		}
		n++
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if n == 0 {
		return errors.New("no turn on standard input")
	}
	return nil
}

func run() error {
	addr := flag.String("http", "", "serve HTTP at this address")
	eviction := flag.Bool("eviction", false, "with -http, report SIGTERM at /eviction in place of exiting")
	many := flag.Bool("serve", false, "answer one turn per line of standard input until it ends")
	ping := flag.Bool("probe", false, "print the checksum of a fixed G.711 workload")
	flag.Parse()
	if flag.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	serving := *addr != ""
	if (*eviction && !serving) || (*ping && (*many || serving)) || (*many && serving) {
		return errors.New("-http, -serve and -probe exclude each other, and -eviction needs -http")
	}
	if *ping {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"probe": "voice-v1", "checksum": probe(), "samples": probeSamples})
	}
	if !serving {
		return stream(os.Stdin, os.Stdout, *many)
	}
	var e evictions
	if *eviction {
		// Agent Substrate snapshots the process after the signal, so it must go on.
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		go func() {
			for range term {
				e.seen.Add(1)
			}
		}()
	}
	srv := http.Server{Addr: *addr, Handler: handler(*eviction, &e), MaxHeaderBytes: 8192,
		ReadHeaderTimeout: 2 * time.Second, ReadTimeout: 4 * time.Second, WriteTimeout: 4 * time.Second, IdleTimeout: 20 * time.Second}
	return srv.ListenAndServe()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
