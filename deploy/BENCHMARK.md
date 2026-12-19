# Offline compression benchmark

This experiment compares the input scan, compression and upload decisions on the same rendered site. It never opens a bucket. The remote listing is a local manifest of object keys, lengths and MD5 checksums. The harness also compares the content type, encoding and cache control headers, which Hugo normally ignores when deciding whether to upload.

## Reproduce on a local site

Build the tagged test binary from this branch at the repository root. Use a disposable output tree. Keep all manifests and cache files outside it.

```sh
work=$(mktemp -d)
go test -c -tags withdeploy,deploybench -o "$work/plan" ./deploy
export GOMAXPROCS=10
export PLAN_DIR=/absolute/path/to/rendered/site
export PLAN_CONFIG="$work/deployment.toml"
cat > "$PLAN_CONFIG" <<'TOML'
[deployment]
[[deployment.targets]]
name = "local"
[[deployment.matchers]]
pattern = '\.html$'
brotli = 5
[[deployment.matchers]]
pattern = '\.(css|js)$'
brotli = 11
[[deployment.matchers]]
pattern = '\.xml$'
gzip = true
TOML

# Generate the reference with the cache disabled.
PLAN_SAVE="$work/original.json" "$work/plan" -test.run '^TestLocalPlan$' -test.v

# Both runs must agree with the uncached reference. The second can reuse encodings.
export PLAN_REMOTE="$work/original.json" PLAN_CACHE="$work/cache"
export PLAN_EXPECT_CHANGES=0 PLAN_EXPECT_UPLOADS=0 PLAN_EXPECT_DELETES=0
PLAN_EXPECT_HITS=0 "$work/plan" -test.run '^TestLocalPlan$' -test.v
"$work/plan" -test.run '^TestLocalPlan$' -test.v
```

For gzip, replace both Brotli settings with `gzip = true` and create a fresh reference and cache. For an incremental run, change the content of a known number of HTML files, set both expected changes and uploads to that count, and keep the original remote manifest. Save the resulting plan with `PLAN_SAVE`. Repeat without `PLAN_CACHE` and compare the two JSON files with `cmp`. A changed cache alone never marks an object as deployed.

The harness uses ten workers, the first target, its include/exclude globs and the configured matcher order. It expects unmodified object keys. `walk` includes file reads and the compression cache. `total` also includes the diff and checksums for uploads. Loading the synthetic listing, reporting, rendering, actual transfers and cloud latency are outside the timer. The cache file contains no paths or file bodies. The benchmark's JSON manifests contain paths and should stay local.

## Full-site experiment, 19 December 2026

A minified multilingual job board (Miranda revision `535a415e`) rendered with Hugo v0.172.3 provided 98,577 output files including 97,099 HTML pages. The generated content came from a saved November 24 snapshot. Deployment tests used Go 1.27.4 on macOS arm64, ten workers and `GOMAXPROCS=10`. The baseline was fork commit `80038c0`. A Go test overlay used the same timing code on each branch, with cache-specific calls omitted on the two uncached builds. The opt-in harness above adds result assertions and omits the temporary tree editor.

For this measurement the two site targets were combined into one local scan covering both groups. The production ordering, parallel precompression, cloud requests and deletion policies are outside the experiment. Both configurations compressed 97,386 files. The Brotli configuration used quality 5 on most HTML and 11 on the home, search and account pages, scripts, stylesheets and selected search JSON. It retained gzip for 178 other files. The gzip comparison replaced all Brotli matchers with gzip and kept all other rules.

### Unchanged output

Each row shows three elapsed times in seconds against the same reference listing, with no concurrent benchmark processes. Both warm rows started from populated on-disk snapshots. A separate run populated each cache against a matching listing.

| Version | Run 1 | Run 2 | Run 3 | Median | Encodes skipped |
|---|---:|---:|---:|---:|---:|
| Stock gzip | 21.342 | 14.936 | 28.768 | 21.342 | 0 |
| Gzip, warm cache | 7.218 | 6.229 | 8.989 | 7.218 | 97,386 |
| Native Brotli | 32.308 | 34.796 | 57.685 | 34.796 | 0 |
| Native Brotli, warm cache | 5.788 | 9.819 | 11.712 | 9.819 | 97,386 |

The single cold-cache runs took 16.332 s for gzip and 28.125 s for Brotli. Cache creation computes the compressed MD5 in the worker pool. Stock Hugo does that later in the diff. The wide timing ranges reflect a shared machine. Use these numbers as local measurements, with no inference about cold-cache speedups or production refresh times.

For a second view of the variability, the three native Brotli trials used 211.29, 213.34 and 212.86 user CPU seconds. The warm trials used 7.73, 7.88 and 7.94. These are process-level measurements from `/usr/bin/time -p`, including the test setup and verification. The timing table above measures elapsed time within the test.

The existing precompression tool took 32.607 s to prepare its output tree in one pass. A separate stock scan and comparison of that prepared tree against its reference took 36.298 s. These are separate measurements of the two operations. The preparation time on its own excludes Hugo's deployment work.

### Incremental output

The incremental trial appended `<!-- incremental update -->` to every hundredth HTML file in lexical order, starting at file 100. Each cached run started with a copy of the original cache and the original listing.

| Version | Elapsed seconds | Uploads | Deletes | Encodes skipped |
|---|---|---:|---:|---:|
| Stock gzip | 18.518 | 970 | 0 | 0 |
| Gzip, warm cache | 8.048, 5.904, 7.521 | 970 | 0 | 96,416 |
| Native Brotli | 33.633 | 970 | 0 | 0 |
| Native Brotli, warm cache | 9.004, 6.294, 6.060 | 970 | 0 | 96,416 |

Each cached manifest matched the corresponding uncached manifest byte for byte, including after edits. Replacing the simulated remote with the edited listing yielded zero uploads and deletions. Those final verification runs took 18.556 s for Brotli and 20.993 s for gzip.

### Size and compatibility

The existing precompressor and both native Brotli runs agreed on the object keys, encoded sizes, MD5 checksums and serving headers across the full unmodified tree. The Brotli configuration used 2,055,905,635 bytes compared with 2,239,927,014 for gzip, a reduction of 8.2%. Each target snapshot used 5,448,384 bytes. The cache stores one record per distinct input and compression setting.

| Manifest | SHA-256 of the local JSON |
|---|---|
| Gzip | `988e52bfcc62a52e269ec28cae362092b1895166111aa345cabd9d6ad8ee9e0d` |
| Brotli | `3b2f94984a6849f69151f829d00c3bac39603d964752deb96b29e2e38e749d71` |
| Gzip after edits | `d33b34efa32d9ab50b0606c622dadced2021d1ff26b4827fb3f39347bb28e9ab` |
| Brotli after edits | `00719ba2d4b536d575f6818e779801ccfdf6e5b79c8b832ba82f79da87133a0d` |
