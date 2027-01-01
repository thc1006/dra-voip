# Cutting a release

A release vX.Y.Z publishes the images and binaries of one commit of `main`, and a tag
chart/X.Y.Z publishes the Helm chart. The workflows `.github/workflows/release.yml` and
`release-chart.yml` build, push and attest them. A maintainer does the steps below.
A release candidate has the tags vX.Y.Z-rc.N and chart/X.Y.Z-rc.N and a draft named
vX.Y.Z-rc.N. It goes through steps 1 to 3 and 5 with these names, but `Chart.yaml` stays
at X.Y.Z. Its draft is never published.

1. On `main`, set `version` and `appVersion` in `deployments/helm/dra-voip/Chart.yaml` to
   X.Y.Z and merge that.

2. Create the GitHub release vX.Y.Z as a draft, before the tag exists:

   ```
   gh release create vX.Y.Z --draft --title vX.Y.Z --notes ''
   ```

   The release workflow uploads only to a draft. Zenodo archives a release once it is
   published, so the draft stays a draft until the last step.

3. Push the tag vX.Y.Z on the commit to release. The release workflow checks the chart's
   appVersion and the state fixture, compares state.db with the previous release, builds
   the binaries and images, scans and pushes the images to ghcr.io/thc1006/dra-voip,
   attests the files and images, and uploads the files to the draft.

   Before it builds anything, it stops unless every core case in `docs/acceptance.md` is
   PASS. This holds for every release, not only the first. For a candidate, it only lists
   the open core cases in the job summary. The check reads only the table of the tagged
   commit, so it does not notice a PASS that was reached on an older commit.

   An image has two attestations. The first command checks its provenance, the second its
   SBOM:

   ```
   gh attestation verify oci://ghcr.io/thc1006/dra-voip/voip-relay:vX.Y.Z --repo thc1006/dra-voip
   gh attestation verify oci://ghcr.io/thc1006/dra-voip/voip-relay:vX.Y.Z --repo thc1006/dra-voip \
     --predicate-type https://spdx.dev/Document/v2.3
   ```

   While the packages are private (step 6), both need `docker login ghcr.io` first.

4. Read `image-vulnerabilities.json` in the draft and bring the section on the images in
   `docs/known-issues.md` up to date: which images have findings, and whether any has a
   fixed version.

5. When the release workflow has passed, push the tag chart/X.Y.Z on a commit whose chart
   has version X.Y.Z. The chart workflow checks the provenance of the release's images,
   sets them in the chart, pushes it to oci://ghcr.io/thc1006/dra-voip/charts and adds it
   to the draft.

6. For a first release only: a new GHCR package is private. Make the packages
   dra-voip/dra-voip-node, dra-voip/voip-controller, dra-voip/voip-relay,
   dra-voip/voip-kamailio-executor and dra-voip/charts/dra-voip public, each in its
   package settings, and check that
   `docker manifest inspect ghcr.io/thc1006/dra-voip/dra-voip-node:vX.Y.Z` and
   `helm show chart oci://ghcr.io/thc1006/dra-voip/charts/dra-voip --version X.Y.Z` work
   without a login.

7. Write the release notes in the draft. Say that the chart sets no relay image and the
   project publishes no RTPengine image, so an install sets `relay.image` to the
   release's voip-relay image, `relay.protocol`, and `relay.rtpengineImage` to an
   RTPengine image it builds, or sets `relayContainers`. Without them the chart does not
   render.

   List the security fixes since the previous release, as `SECURITY.md` says.

8. From the second release on: in a cluster without a ControlTerm, install the previous
   release's chart with `witness.source` kamailio, upgrade to this one and go back to the
   install's revision, as
   [the guide](docs/operations.md#upgrading-and-rolling-back-the-chart) says for a
   revision that has the ControlTerm. The guide's way back was first run with one chart and
   a change of values.

9. Publish the draft.

10. Keep the release's state fixture for later releases to read, in a pull request:

    ```
    mkdir internal/state/testdata/state/vX.Y.Z
    git archive vX.Y.Z internal/state/testdata/state/HEAD |
      tar -x --strip-components=5 -C internal/state/testdata/state/vX.Y.Z
    go test ./internal/state -run TestReleaseFixtures
    ```
