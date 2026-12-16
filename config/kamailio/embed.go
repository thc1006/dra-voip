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

// Package kamailio holds the Kamailio configs.
package kamailio

import _ "embed"

// G0 is g0.cfg.
//
//go:embed g0.cfg
var G0 []byte

// G2 is g2.cfg.
//
//go:embed g2.cfg
var G2 []byte

// G2SQL is g2.sql, which g2.cfg's database needs beyond Kamailio's schema.
//
//go:embed g2.sql
var G2SQL []byte
