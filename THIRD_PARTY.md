# Third-party tools under the GPL

This repository contains no GPL code and no code copied from GPL projects. The tools below
are under the GPL. Each one is fetched at a pinned version, or built from pinned source, on
the machine that runs the builds and tests, as the table says. None of them is distributed
with this repository.

| Tool | License | Pinned version | Fetched or built | Used for |
|---|---|---|---|---|
| pjproject (pjsua) | GPL-2.0-or-later | 2.18-35-g24abb067, the 2.18.x branch with the fixes for the advisories published 2026-12-01 to 2026-12-18, commit `24abb0677caced2713848078e24611a7ce6d1692` | Built from source with the pjsua test image, which applies a two-line patch that flushes the WAV recorder. The image links pjsua with this project's own `main`, `images/pjsua/jbmain.c`, in place of pjsua's `main.c`, to add jitter buffer options. A second image, `pjsua-dtls`, also links Debian's OpenSSL (Apache-2.0) for DTLS-SRTP. The `upstream`-tagged mu-law test also fetches one source file, `alaw_ulaw_table.c`. | SIP user agents that place test calls and record the audio |
| RTPengine | GPL-3.0 | mr26.0.1.33, commit `157ad8d360fdfd7652d22e89baaf577a8c09100b` | Built from source with the RTPengine test image | The media relay under test |
| RTPengine in KubeVoIP's relay image | GPL-3.0 | Debian's `rtpengine-daemon` 10.5.3.5-1 on bookworm, in `ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:24c144dab013d1a1c0b5ed663391a7d4b0042c5383bb833ad52ddd97f1897a8e` | Pulled by digest by the kind cluster of `test/baselines/kubevoip.sh` and `test/baselines/samehost.sh`, from `deployments/baselines/kubevoip/relay.yaml` | The relay of the KubeVoIP comparison baselines |
| Kamailio | GPL-2.0-or-later | 6.1.6, image `ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4` | Pulled by digest by the user, or by the `media` job in CI. `g0run` and the `g0a`-tagged tests run it but never pull it, and `g0run` prints the `podman pull` command when it is missing. It runs with this project's own config, `config/kamailio/g0.cfg`. | The SIP proxy in the tests |
| SIPp | GPL-2.0-or-later; two source files are under a BSD license | v3.8.1, commit `edf1cc7b1d66d16ea0d680e86ecd94acc97be82f` | Built from source with the SIPp test image | SIP call load in later test stages |
| golangci-lint | GPL-3.0 | v2.15.0, commit `25c5369a93aacb8cccea0d46e1569ca4a194564d` | Release archive fetched by `make lint` on Linux and macOS (amd64 and arm64) and checked against a pinned sha256; built with `go run` on other platforms or with `GOLANGCI_LINT_FROM_SOURCE=1` | Go lint checks |
| ShellCheck | GPL-3.0-or-later | v0.10.0, commit `37dfb67768db726092fde482d338943d678e6988` | Release archive fetched by `make verify` and by the `workflow-lint` job in CI on Linux (x86_64 and aarch64) and checked against a pinned sha256 | Lint of the shell scripts and of the workflows' `run:` scripts |
| netplan.io (`libnetplan1`, `python3-netplan`) | GPL-3.0 | Debian's 1.1.2-7 on trixie | Debian packages fetched by `hack/fetch-cloud-init.sh` and the `unit` job in CI, each checked against a pinned sha256, and unpacked, not installed | cloud-init's check of the lab VMs' network config in TestCloudInitSchema |

The licenses come from each project's license file and source headers at the pinned
version.

The test images are built on a developer's machine or by the `images` job in CI, and they
are not published. CI keeps them out of the Actions cache and out of uploaded artifacts,
since both are readable by anyone in a public repository. The images also install Debian
packages, each under its own license, from snapshot.debian.org at a fixed point in time.

In a deployment, the user provides the RTPengine and Kamailio images. This project does
not publish an image that contains either of them.

## Files copied from other projects

| File | License | Copied from | Changes |
|---|---|---|---|
| `hack/lab/vm/containerd.service` | Apache-2.0 | `containerd.service` of containerd v2.3.8 | A comment that names where it comes from |

The attribution notice in containerd's NOTICE file reads: "Docker. Copyright 2012-2015
Docker, Inc. This product includes software developed at Docker, Inc.
(https://www.docker.com)." The file goes on with a note on export controls.
