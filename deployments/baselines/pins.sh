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

# shellcheck shell=bash

# The versions of KubeVoIP and MetalLB that B02 and B03 run, for the
# scripts that source this file.
# shellcheck disable=SC2034

# KubeVoIP's release v0.6.8 is commit 6fc8ec239ed9b7b62e91687c699baf2ece430c61;
# the sha256 is that of the chart's layer on ghcr.io.
kv_chart=oci://ghcr.io/kubevoip/charts/kubevoip
kv_version=0.6.8
kv_sha256=615652b9f97e5f65db354c911de9881f44e9e69147778116fea8c4c1bab741e1
kv_images=(
  ghcr.io/kubevoip/kubevoip:v0.6.8@sha256:41c603a936424c813830a18fa44c7ef6a84c5aac421609acd3b0a01507b7f171
  ghcr.io/kubevoip/kubevoip-kamailio:v0.5.0@sha256:6c4aafd3b35aa95b663e445805aad8c57e0cfaf463d5b93c7180f3cb333a49b8
  ghcr.io/kubevoip/kubevoip-rtpengine:v0.5.0@sha256:24c144dab013d1a1c0b5ed663391a7d4b0042c5383bb833ad52ddd97f1897a8e
)
metallb_url=https://raw.githubusercontent.com/metallb/metallb/v0.16.2/config/manifests/metallb-native.yaml
metallb_sha256=e5f7c268f114c446dc60aaad71b7cabf861f637743e033e354d7d48592807c6d
metallb_images=(
  quay.io/metallb/controller:v0.16.2@sha256:34a6f107f29c4fc6e9d084a7f3bdb781aae7b5ee2b534195a2775ab68c09c503
  quay.io/metallb/speaker:v0.16.2@sha256:01666518b091a6651d68891c802db84b2219495d7e0e41c2e61c46f9976be231
)
