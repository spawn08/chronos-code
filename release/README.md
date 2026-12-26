# Reproducible Release Inputs

Chronos Code currently uses a sibling `../chronos` replacement for local development. Releases do not select whatever happens to be in that directory: `.github/workflows/release.yml` checks out the full commit in `chronos.version` into a clean sibling directory, verifies `HEAD`, and creates a temporary Go workspace containing exactly those two checkouts.

To advance the dependency:

1. Publish the required Chronos commit to `spawn08/chronos`.
2. Replace `chronos.version` with its full 40-character commit ID.
3. Run the release workflow from a clean checkout.
4. Review the generated SPDX SBOM, `SHA256SUMS`, provenance attestation, and Sigstore verification output.

The workflow replaces slashes in the ref name with hyphens for both the binary version and asset names. For example, PR ref `3/merge` produces `chronos-code-3-merge-linux-amd64.tar.gz`. Release tags such as `v1.2.3` are unchanged.
