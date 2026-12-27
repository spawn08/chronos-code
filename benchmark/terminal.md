# Terminal response time and build size

These are local measurements against `2fa93fd`, not a comparison of model accuracy, inference latency or provider costs. The offline runtime fixture uses a scripted provider. No benchmark thresholds or golden answers were changed.

## Interactive latency

Apple M4 Pro, macOS arm64, Go 1.26.0, 120 × 32 terminal cells. Entries are medians of five runs, using the same benchmark bodies on both revisions. The click benchmark alternates cells on a plain line; it includes hit testing and selection, not browser or file I/O. The stream benchmark changes the active reply over 1,700 rows of history and renders a complete frame. These tests exclude terminal emulator paint time.

| Operation | Main | Updated | Allocated per operation, main → updated |
|---|---:|---:|---:|
| Click, 30 input rows | 2.43 µs | 2.70 µs | 4,025 → 634 B |
| Click, 3,000 input rows | 51.84 µs | 2.71 µs | 207,863 → 634 B |
| Drag frame, 3,000 input rows | 34.89 µs | 29.18 µs | 17,215 → 13,450 B |
| Stream frame | 1,815.77 µs | 34.97 µs | 221,838 → 39,636 B |

Link detection adds a small fixed cost on short histories. Long histories benefit because a click no longer joins and rescans the entire transcript. The viewport measures only visible rows. Streaming reuses history rows until history or layout changes, with a fallback for byte-limited tails.

```bash
export GOTOOLCHAIN=go1.26.0
go test -tags "$(make -s grammar-tags)" ./internal/tui \
  -run '^$' -bench Transcript -count=5 -benchtime=500ms
```

## Build profiles

| Profile | Main (bytes) | Updated (bytes) |
|---|---:|---:|
| Release, Linux amd64 | 58,405,026 | 58,122,402 |
| Core, macOS arm64 | 58,097,250 | 57,772,610 |
| Slim, Linux amd64 | — | 45,424,802 |

`size-check-core` targets the host. Compare only like architectures. Slim omits packaged non-Go syntax parsers and LSP; it is not a drop-in performance comparison for multi-language navigation.

```bash
export GOTOOLCHAIN=go1.26.0
out=$(mktemp -d)
make size-check size-check-core BIN_DIR="$out"
make build-slim GOOS=linux GOARCH=amd64 BIN_DIR="$out"
wc -c "$out"/*
```

For local efficiency and request-shape checks, run `make eval` and `make eval-fixture`. Neither is a live, paired coding benchmark. Use the [runtime evaluation guide](runtime/README.md) to choose a model and a comparison protocol before making claims about task quality or billed cost.
