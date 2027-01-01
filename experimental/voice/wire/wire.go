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

// Package wire carries one bounded text suggestion between the voice endpoint
// and a worker.
package wire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Limit is the most bytes of an encoded Turn. JSON writes a "<" as six.
const Limit = 8192

// Turn is one request to a worker. The answer is the same Turn, with the
// text the worker suggests.
type Turn struct {
	Session string `json:"session"`
	Epoch   uint64 `json:"epoch"`
	Turn    uint64 `json:"turn"`
	Request string `json:"request"`
	Text    string `json:"text"`
}

// Valid reports whether every field is set, short and free of control
// characters.
func (t Turn) Valid() bool {
	if t.Epoch == 0 || t.Turn == 0 || len(t.Session) > 128 || len(t.Request) > 128 || len(t.Text) > 512 {
		return false
	}
	for _, v := range []string{t.Session, t.Request, t.Text} {
		if strings.TrimSpace(v) == "" || !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) {
			return false
		}
	}
	return true
}

// Decode reads one Turn from r and refuses anything after it.
func Decode(r io.Reader) (Turn, error) {
	b, err := io.ReadAll(io.LimitReader(r, Limit+1))
	if err != nil {
		return Turn{}, fmt.Errorf("read turn: %w", err)
	}
	if len(b) > Limit || !utf8.Valid(b) {
		return Turn{}, errors.New("turn is too long or not UTF-8")
	}
	if err := checkKeys(b); err != nil {
		return Turn{}, err
	}
	var t Turn
	d := json.NewDecoder(bytes.NewReader(b))
	if err := d.Decode(&t); err != nil {
		return Turn{}, fmt.Errorf("decode turn: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Turn{}, errors.New("data after the turn")
	}
	if !t.Valid() {
		return Turn{}, errors.New("turn has a missing or bad field")
	}
	return t, nil
}

// checkKeys refuses the repeated keys, other spellings and unknown fields
// that encoding/json takes.
func checkKeys(b []byte) error {
	d := json.NewDecoder(bytes.NewReader(b))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return errors.New("turn is not a JSON object")
	}
	left := map[string]bool{"session": true, "epoch": true, "turn": true, "request": true, "text": true}
	for d.More() {
		t, err := d.Token()
		if err != nil {
			return fmt.Errorf("decode turn: %w", err)
		}
		key, _ := t.(string)
		if !left[key] {
			return fmt.Errorf("unknown or repeated field %q", key)
		}
		delete(left, key)
		if err := d.Decode(new(json.RawMessage)); err != nil {
			return fmt.Errorf("decode turn: %w", err)
		}
	}
	return nil
}

// client follows no redirect and, unlike http.DefaultClient, takes no proxy
// from the environment: a turn goes to the named worker only.
var client = http.Client{
	Transport:     &http.Transport{IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Ask sends t to the worker at base and returns the text of its answer.
// The endpoint still checks its grant and the text before it plays anything.
func Ask(ctx context.Context, base string, t Turn) (string, error) {
	u, err := turnURL(base)
	if err != nil {
		return "", err
	}
	if !t.Valid() {
		return "", errors.New("turn has a missing or bad field")
	}
	b, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(b))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("worker status %d", res.StatusCode)
	}
	got, err := Decode(res.Body)
	if err != nil {
		return "", err
	}
	text := got.Text
	got.Text = t.Text
	if got != t {
		return "", errors.New("the worker answered another turn")
	}
	return text, nil
}

func turnURL(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("worker URL: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("worker URL needs http or https and a host")
	}
	if u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("worker URL takes no user, path, query or fragment")
	}
	return u.Scheme + "://" + u.Host + "/turn", nil
}
