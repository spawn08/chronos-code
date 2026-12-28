# Reproducible Release Inputs

Chronos Code currently uses a sibling `../chronos` replacement for local development. Releases do not select whatever happens to be in that directory: `.github/workflows/release.yml` checks out the full commit in `chronos.version` into a clean sibling directory, verifies `HEAD`, and creates a temporary Go workspace containing exactly those two checkouts.

To advance the dependency:

1. Publish the required Chronos commit to `spawn08/chronos`.
2. Replace `chronos.version` with its full 40-character commit ID.
3. Run the release workflow from a clean checkout.
4. Review the generated SPDX SBOM, `SHA256SUMS`, provenance attestation, and Sigstore verification output.

The workflow replaces characters outside `a-zA-Z0-9._+-` in the ref name with hyphens for both the binary version and asset names. For example, PR ref `3/merge` produces `chronos-code-3-merge-linux-amd64.tar.gz`. Release tags such as `v1.2.3` are unchanged.

## Token vocabulary packing

`make build`, `make build-core`, `make build-slim`, `make build-release`,
`make install` and `make test` use a temporary Go build overlay. The release
workflow uses the same `build-full` recipe as local builds. Plain `go build`
and `go test` use the original dependency, without the size optimization.

`scripts/packvocab` reads the pinned tokenizer from Go's module cache. It
replaces only the four generated vocabulary map literals with length-prefixed
token bytes in rank order. A zero length preserves a reserved rank. The codec
still builds each map once, on demand, with keys pointing into read-only data.
There is no runtime download or decompression. Neither the module cache nor
`go.mod` on disk is modified. `go version -m` shows the local overlay as a
replacement for the pinned tokenizer version.

On a tokenizer upgrade, check the generated files and rank layout, then verify
`go test ./scripts/packvocab` against the unmodified dependency before updating
the version guard or expected digests. `make test` checks the packed version
against the same token bytes and ranks for all five encodings.
