# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

SHELL := bash
.SHELLFLAGS := -o errexit -o nounset -o pipefail -c

GO ?= go
GOFMT ?= $(shell $(GO) env GOROOT)/bin/gofmt
SHELLCHECK ?= shellcheck

.PHONY: test verify verify-gofmt verify-govet verify-gomod verify-shellcheck

test:
	$(GO) test -race ./...

verify: verify-gofmt verify-govet verify-gomod verify-shellcheck

verify-gofmt:
	@out=$$(hack/ls-files.sh '*.go' | xargs -0 -r $(GOFMT) -l); \
	if [[ -n $$out ]]; then echo "needs gofmt -w:" >&2; echo "$$out" >&2; exit 1; fi

verify-govet:
	$(GO) vet ./...

verify-gomod:
	$(GO) mod tidy -diff

verify-shellcheck:
	hack/ls-files.sh '*.sh' | xargs -0 -r $(SHELLCHECK)
