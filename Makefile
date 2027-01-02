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
TEST_TARGETS := test-plain test-faults test-baseline test-baseline-node test-e2e
# On a loaded runner the slowest packages pass in up to 15 minutes. With 25,
# a test-faults package that starts 54 minutes into the unit job times out
# before the job's cancel at 80, which would lose go test's panic dump.
# -count=1: go test does not see which files a test's child processes read,
# so it can report the old result of a test whose script changed.
# -parallel=4: tests of test/e2e/g2/sip hold whole calls in memory, so
# fewer of them at once need less.
$(TEST_TARGETS): export GOFLAGS := $(strip -count=1 $(GOFLAGS) -timeout=25m -parallel=4)
GOFMT ?= $(shell $(GO) env GOROOT)/bin/gofmt
SHELLCHECK ?= hack/shellcheck.sh
# Its release binary must be built with a Go at least as new as go.mod's,
# as the pinned one is. Checksums are in hack/golangci-lint.sh.
GOLANGCI_LINT_VERSION := v2.15.0
GOLANGCI_LINT_FLAGS ?=

# Build tags whose files must be vetted and linted too. lint runs a second
# time without g0a, dravoip_faults and rtpengine263, for the files that build
# only without them.
GO_BUILD_TAGS_BASE := upstream,markerfull,clockprobe,e2e
GO_BUILD_TAGS := $(GO_BUILD_TAGS_BASE),g0a,dravoip_faults,rtpengine263

.PHONY: test $(TEST_TARGETS) smoke-g0a lint verify apply-crds verify-boilerplate verify-gofmt verify-govet verify-gomod verify-shellcheck verify-hack verify-endpoint-vectors verify-ci-deps verify-codegen verify-diagrams fetch-codegen clockprobe test-clockprobe lab-tools print-build-tags nftclock test-nftclock demo demo-handover demo-sharedip baselines-kubevoip baselines-samehost baseline-g0a diagrams

# Each fails if it leaves files in its TMPDIR; make -j runs them at once.
test: $(TEST_TARGETS)

test-plain:
	hack/fresh-tmp.sh $(GO) test -race ./...

# The fault points under internal/, the commands that a lab builds with
# them, and the other tests that build with them, except test/admission,
# which needs kube-apiserver, and test/e2e/g3 and its run command, which
# take over three minutes each.
test-faults:
	hack/fresh-tmp.sh $(GO) test -race -tags dravoip_faults ./internal/... ./cmd/... ./test/e2e/g1/... ./test/e2e/g2/... \
	  ./test/e2e/g3/cmd/expansion ./test/e2e/g3/cmd/judge ./test/media/cmd/g0run \
	  ./hack/demo/inventory ./hack/demo/manifests

# The packages that differ in the baseline build of B01.
test-baseline:
	hack/fresh-tmp.sh $(GO) test -race -tags dravoip_baseline ./pkg/endpoint/... ./internal/relay/...
	hack/fresh-tmp.sh $(GO) test -race -tags dravoip_baseline -run '^TestBaseline' ./internal/controller/

# The node tests of that build, of which the five named below must report
# that they passed. Many of the others prepare claims, which that build
# does not do.
test-baseline-node:
	out=$$(hack/fresh-tmp.sh $(GO) test -race -v -tags dravoip_baseline -run '^(TestOtherAuthorityRefused|TestAuthorizeOtherAuthority|TestOverlapAcrossAuthorities|TestBaseline.*)$$' ./internal/node/ 2>&1) || \
	  { printf '%s\n' "$$out"; exit 1; }; \
	printf '%s\n' "$$out"; \
	grep -q '^--- PASS: TestOtherAuthorityRefused ' <<<"$$out" && grep -q '^--- PASS: TestAuthorizeOtherAuthority ' <<<"$$out" && \
	  grep -q '^--- PASS: TestBaselineRunReadyWhenStarted ' <<<"$$out" && \
	  grep -q '^--- PASS: TestBaselineRunNotReadyBeforeRound ' <<<"$$out" && grep -q '^--- PASS: TestOverlapAcrossAuthorities ' <<<"$$out"

# The e2e builds of test/e2e/g1 and test/e2e/kind, without the tests
# that need kind or the lab.
test-e2e:
	hack/fresh-tmp.sh $(GO) test -race -tags e2e -skip '^(TestG1|TestUpgradeRollback|TestRelayRulesUpgrade|TestNodeHandover|TestNodeHandoverFromOld|TestNodeHandoverUpAndDown|TestNodeHandoverKilled|TestNodeHandoverAPIAway|TestNodeHandoverAPIAwayLong|TestNodeRolloutAPIAway|TestNodeHandoverPartitions|TestAddressPartitions|TestD11|TestD11G2|TestCoolingBootLab)$$' ./test/e2e/g1/ ./test/e2e/kind/

# The M01 call and the port-block call on rootless podman, with the images
# of hack/build-images.sh, through g0run, the way CI is to run them; each
# run directory is printed first. The port block runs when M01 fails too,
# and either failing fails the target. Each run needs MemAvailable over
# SMOKE_MIN_AVAILABLE_GIB, 4 by default or the caller's
# DRAVOIP_MIN_AVAILABLE_GIB; set it higher to keep room for other work, as
# with SMOKE_MIN_AVAILABLE_GIB=64. DRAVOIP_PODMAN_ROOT and
# DRAVOIP_PODMAN_RUNROOT, set together, run both in that libpod instance.
SMOKE_MIN_AVAILABLE_GIB ?= $(or $(DRAVOIP_MIN_AVAILABLE_GIB),4)
smoke-g0a: nftclock
	$(GO) build -o _output/bin/ ./test/media/cmd/g0run
	m01=0; portblock=0; \
	_output/bin/g0run m01 -out-root _output/g0a -min-available $(SMOKE_MIN_AVAILABLE_GIB) || m01=$$?; \
	_output/bin/g0run portblock -out-root _output/g0a -min-available $(SMOKE_MIN_AVAILABLE_GIB) || portblock=$$?; \
	echo "g0run m01: exit $$m01; g0run portblock: exit $$portblock"; \
	[[ $$m01 == 0 && $$portblock == 0 ]]

# A G0a baseline suite on rootless podman in G0a's own libpod instance,
# with the approved G0A_ORACLE: it plans the suite under _output/suites,
# prints its directory and captures its runs. Run it under
# gate.sh --podman, and the analysis, g0run suite analyze -dir DIR
# -oracle $(G0A_ORACLE), outside. SUITE=DIR goes on with the suite in
# DIR, so that the capture can be split over several gates.
G0A_ORACLE ?= test/media/oracle/approved/d9677a3cbd56120733414244d6fcde8e0c5250aec07529ba60ff8fa22ee2ff6d.json
G0A_PODMAN_ROOT ?= $(HOME)/.local/share/dra-voip/g0a-podman
G0A_PODMAN_RUNROOT ?= /run/user/$(shell id -u)/dra-voip-g0a-podman
baseline-g0a:
	CGO_ENABLED=0 $(GO) build -o _output/bin/ ./test/media/cmd/nftclock ./test/media/cmd/pidwatch \
		./test/media/cmd/ngquery ./test/media/cmd/injector
	$(GO) build -o _output/bin/ ./test/media/cmd/g0run
	dir='$(SUITE)'; \
	[[ -n $$dir ]] || dir=$$(_output/bin/g0run suite new -env g0a-podman -oracle $(G0A_ORACLE) -out-root _output/suites) || exit; \
	echo "$$dir"; \
	_output/bin/g0run suite capture -dir "$$dir" -oracle $(G0A_ORACLE) -- \
		-podman-root $(G0A_PODMAN_ROOT) -podman-runroot $(G0A_PODMAN_RUNROOT)

# Once with GO_BUILD_TAGS and race, once without g0a, dravoip_faults,
# rtpengine263 and race for the files that build only without them, once
# with GOOS=darwin for those that build only off Linux, and once with
# dravoip_baseline for the packages that differ in the baseline build.
lint:
	GO=$(GO) GOLANGCI_LINT_VERSION=$(GOLANGCI_LINT_VERSION) hack/golangci-lint.sh run --build-tags $(GO_BUILD_TAGS),race $(GOLANGCI_LINT_FLAGS) ./...
	GO=$(GO) GOLANGCI_LINT_VERSION=$(GOLANGCI_LINT_VERSION) hack/golangci-lint.sh run --build-tags $(GO_BUILD_TAGS_BASE) $(GOLANGCI_LINT_FLAGS) ./...
	GOLANGCI_LINT_GOOS=darwin GO=$(GO) GOLANGCI_LINT_VERSION=$(GOLANGCI_LINT_VERSION) hack/golangci-lint.sh run $(GOLANGCI_LINT_FLAGS) ./...
	GO=$(GO) GOLANGCI_LINT_VERSION=$(GOLANGCI_LINT_VERSION) hack/golangci-lint.sh run --build-tags dravoip_baseline $(GOLANGCI_LINT_FLAGS) \
		./pkg/endpoint/... ./internal/relay/... ./internal/node/... ./internal/controller/...

verify: verify-boilerplate verify-gofmt verify-govet verify-gomod verify-shellcheck verify-hack verify-endpoint-vectors verify-ci-deps verify-codegen verify-diagrams

verify-boilerplate:
	hack/verify-boilerplate.sh

verify-gofmt:
	@out=$$(hack/ls-files.sh '*.go' | xargs -0 -r $(GOFMT) -l); \
	if [[ -n $$out ]]; then echo "needs gofmt -w:" >&2; echo "$$out" >&2; exit 1; fi

# GOOS=darwin vets the files that build only off Linux, and with the tags
# finds tagged files that use names only Linux defines. ./... leaves out a
# package whose files all need Linux, so the two package lists must match.
verify-govet:
	$(GO) vet ./...
	$(GO) vet -tags $(GO_BUILD_TAGS) ./...
	$(GO) vet -tags dravoip_baseline ./...
	GOOS=darwin $(GO) vet ./...
	GOOS=darwin $(GO) vet -tags $(GO_BUILD_TAGS) ./...
	diff <($(GO) list ./...) <(GOOS=darwin $(GO) list ./...)

verify-gomod:
	$(GO) mod tidy -diff

# Eight processes at a time; -x reads a sourced script that another one was given.
# The first call fetches shellcheck once for all.
verify-shellcheck:
	$(SHELLCHECK) --version >/dev/null
	hack/ls-files.sh '*.sh' | xargs -0 -r -n 4 -P 8 $(SHELLCHECK) -x

verify-codegen:
	GO=$(GO) hack/verify-codegen.sh

# The modules verify-codegen_test.sh reads from the cache; a network
# failure fails here and not one of its checks.
fetch-codegen:
	GO=$(GO) hack/verify-codegen.sh -fetch

# These run the real labctl, so verify-hack leaves them out on a host with a
# lab. GitHub's own runners have none: there they always run, and fail if
# no-lab.sh does.
LABCTL_TESTS := hack/lab/down_fake_test.sh hack/lab/job_ssh_test.sh

# Self-tests of the hack scripts, run at once, the slowest first.
# install_test.sh checks that the working directory, the tree, stays as it
# was, so it runs after the others.
verify-hack: fetch-codegen
	hack/run-tests.sh \
		hack/demo/demo_test.sh \
		hack/build-images_test.sh \
		hack/ci-deps_test.sh \
		hack/ci-stack_test.sh \
		hack/ci-superseded_test.sh \
		hack/upgrade-base_test.sh \
		hack/golangci-lint_test.sh \
		hack/shellcheck_test.sh \
		hack/verify-boilerplate_test.sh \
		hack/verify-dco_test.sh \
		hack/sync-labels_test.sh \
		hack/git-env_test.sh \
		hack/lab/clockprobe/resp_test.sh \
		hack/verify-evidence-mask_test.sh \
		hack/archive-suite_test.sh \
		hack/fetch-suite-artifacts_test.sh \
		hack/endpoint-vectors_test.sh \
		hack/diagrams_test.sh \
		hack/verify-codegen_test.sh \
		$$(if hack/lab/no-lab.sh || [[ $${RUNNER_ENVIRONMENT:-} == github-hosted ]]; then echo $(LABCTL_TESTS); \
			else echo "left out: $(LABCTL_TESTS)" >&2; fi) \
		hack/fetch-control-plane_test.sh \
		hack/fetch-helm_test.sh \
		hack/fetch-cloud-init_test.sh \
		hack/fetch-timeouts_test.sh \
		hack/fresh-tmp_test.sh \
		hack/unit-memory_test.sh \
		hack/content-mtimes_test.sh \
		hack/run-tests_test.sh \
		hack/lib/selftest_test.sh \
		hack/go-mod-download_test.sh \
		hack/pull-image_test.sh \
		hack/scan-images_test.sh \
		hack/kill-after_test.sh \
		hack/kind/build-node-image_test.sh \
		hack/kind/cluster_test.sh \
		hack/kind/config_test.sh \
		hack/kind/kept-images_test.sh \
		hack/kind/nft_test.sh \
		hack/demo/sharedip_test.sh \
		hack/demo/handover_test.sh \
		hack/demo/failures_test.sh \
		hack/demo/timeline_test.sh \
		test/baselines/kubevoip_test.sh \
		test/baselines/samehost_test.sh \
		test/e2e/g3/b02_test.sh \
		test/e2e/g3/d03_test.sh \
		test/e2e/g3/d12_test.sh \
		test/e2e/g3/upgrade_test.sh \
		hack/lab/lab-tools_test.sh \
		hack/lab/lab_test.sh \
		hack/lab/d11_test.sh \
		hack/lab/g2path_test.sh \
		hack/lab/g2stage_test.sh \
		hack/lab/lib_test.sh \
		hack/lab/no-lab_test.sh \
		hack/lab/previous-logs_test.sh \
		hack/lab/vm/etcd_test.sh \
		test/e2e/g2/workerdrv_test.sh \
		test/e2e/g2/m04/m04lab_test.sh \
		test/e2e/g2/sipcase_test.sh \
		test/e2e/g2/soak/soak_test.sh \
		test/e2e/voice/voice_test.sh \
		hack/release/build-binary_test.sh \
		hack/release/package-chart_test.sh \
		hack/release/push-images_test.sh \
		hack/release/spdx_test.sh \
		hack/release/state-compat_test.sh
	hack/lab/vm/install_test.sh

# The tag sets above, one per line; CI lists the modules of each.
print-build-tags:
	@echo $(GO_BUILD_TAGS)
	@echo $(GO_BUILD_TAGS_BASE)

# The endpoint test vectors, recomputed with sha256sum.
verify-endpoint-vectors:
	hack/endpoint-vectors.sh -check

# The packages each path-filtered CI job builds, as its changes job reads them.
verify-ci-deps:
	GO=$(GO) hack/ci-deps.sh -check hack/ci-deps $(GO_BUILD_TAGS_BASE) $(GO_BUILD_TAGS)

# The SVGs of docs/diagrams, rendered again from their Mermaid sources. Needs
# podman and pulls the pinned mermaid-cli image, about 0.6 GB.
diagrams:
	hack/diagrams.sh

# Each SVG carries the hash of its source; this compares them without podman.
verify-diagrams:
	hack/diagrams.sh -check

# The demo on kind; each run in its own directory under _output/demo.
demo:
	hack/demo/demo.sh _output/demo/$$(date -u +%Y%m%dT%H%M%SZ)

# A block handed between relays of two namespaces on kind, with a restart
# of dra-voip-node during a call; each run in its own directory under
# _output/demo-handover. nightly-kind.yml runs the script every night.
demo-handover:
	hack/demo/handover.sh _output/demo-handover/$$(date -u +%Y%m%dT%H%M%SZ)

# Two relays on one worker's address, each on its own block, with a call
# through each at the same time; each run in its own directory under
# _output/demo-sharedip. nightly-kind.yml runs the script too.
demo-sharedip:
	hack/demo/sharedip.sh _output/demo-sharedip/$$(date -u +%Y%m%dT%H%M%SZ)

# The demo's call through KubeVoIP's relay on kind, each run under
# _output/baselines/kubevoip; CI does not run it.
baselines-kubevoip:
	test/baselines/kubevoip.sh _output/baselines/kubevoip/$$(date -u +%Y%m%dT%H%M%SZ)

# The demo's call through a DRA relay and KubeVoIP's on the same workers,
# each run under _output/baselines/samehost; CI does not run it.
baselines-samehost:
	test/baselines/samehost.sh _output/baselines/samehost/$$(date -u +%Y%m%dT%H%M%SZ)

# Static builds of the lab's clock probe programs.
clockprobe:
	mkdir -p _output/clockprobe
	$(CC) -O2 -static -Wall -Wextra -Werror -o _output/clockprobe/resp hack/lab/clockprobe/resp.c
	$(CC) -O2 -static -Wall -Wextra -Werror -o _output/clockprobe/probe hack/lab/clockprobe/probe.c

# The lab tools for the lab host, static, with the full commit ID, and the
# script that archives a G0b suite there: make
# expands $(shell ...) here, where $(git ...) would be one of its own
# variables, empty. A short or SHA-1 commit is refused, not padded.
LAB_COMMIT = $(shell git rev-parse --verify 'HEAD^{commit}')
LAB_FORMAT = $(shell git rev-parse --show-object-format)
LAB_DIRTY = $(if $(shell git status --porcelain),true,false)$(if $(filter-out 0,$(.SHELLSTATUS)),$(error lab-tools: git status failed))
LAB_DESCRIBE = $(shell git describe --always --dirty)
LAB_LDFLAGS = -X github.com/thc1006/dra-voip/test/media/labctl.commit=$(LAB_COMMIT) \
	-X github.com/thc1006/dra-voip/test/media/labctl.dirty=$(LAB_DIRTY) \
	-X github.com/thc1006/dra-voip/test/media/labctl.describe=$(LAB_DESCRIBE)
lab-tools: clockprobe
	@[[ $(LAB_COMMIT) =~ ^[0-9a-f]{64}$$ && $(LAB_FORMAT) == sha256 ]] || \
		{ echo "lab-tools: commit '$(LAB_COMMIT)' is not a SHA-256 object ID" >&2; exit 1; }
	mkdir -p _output/lab/bin
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LAB_LDFLAGS)' -o _output/lab/bin/ ./test/media/cmd/labctl ./test/media/cmd/g0run \
		./test/media/cmd/nftclock ./test/media/cmd/pidwatch ./test/media/cmd/ngquery ./test/media/cmd/injector ./test/media/cmd/resetprobe \
		./test/media/cmd/labcap
	cp _output/clockprobe/probe _output/clockprobe/resp hack/archive-suite.sh _output/lab/bin/

# Needs podman and the nft-helper image, so verify does not run it.
test-clockprobe:
	hack/lab/clockprobe/container_test.sh

# Helm never upgrades the chart's crds/: run this before each helm upgrade.
# Helm owns the fields of the CRDs it installed, so a changed schema
# conflicts without --force-conflicts.
KUBECTL ?= kubectl
apply-crds:
	$(KUBECTL) apply --server-side --force-conflicts --field-manager=dra-voip-crds -f deployments/helm/dra-voip/crds/

# nftclock, static, for nft-helper containers to mount read-only.
nftclock:
	CGO_ENABLED=0 $(GO) build -o _output/bin/nftclock ./test/media/cmd/nftclock

# Needs podman and the nft-helper image, so verify does not run it.
test-nftclock:
	hack/nftclock_container_test.sh
