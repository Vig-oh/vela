#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../../.." && pwd)"
DIR="$ROOT/tests/bench/vs_rust"
VELA="$ROOT/vela"
TMP="$(mktemp -d "${TMPDIR:-/tmp}/vela_vs_rust.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

export PATH="$HOME/.cargo/bin:$PATH"

if [[ ! -x "$VELA" ]]; then
  echo "Building ./vela..."
  (cd "$ROOT" && go build -o "$VELA" ./cmd/vela)
fi

if ! command -v rustc >/dev/null 2>&1; then
  echo "Error: rustc not found on PATH (or ~/.cargo/bin)." >&2
  exit 1
fi

echo "=== Environment ==="
echo "OS/Arch: $(uname -srm)"
if command -v nproc >/dev/null 2>&1; then
  echo "CPUs:    $(nproc)"
fi
echo "Vela:    $("$VELA" version 2>/dev/null || echo 'local build')"
echo "Go:      $(go version)"
echo "GCC:     $(gcc --version | head -n 1)"
echo "rustc:   $(rustc --version)"
echo

echo "=== Compiling (--release / -C opt-level=3) ==="
"$VELA" build "$DIR/bench.vela" -o "$TMP/bench_vela" --release --no-cache
rustc -C opt-level=3 "$DIR/bench.rs" -o "$TMP/bench_rust"

VELA_SIZE="$(LC_ALL=C du -h "$TMP/bench_vela" | cut -f1)"
RUST_SIZE="$(LC_ALL=C du -h "$TMP/bench_rust" | cut -f1)"
echo "Binary size (unstripped): Vela=$VELA_SIZE  Rust=$RUST_SIZE"
echo

extract_ms() {
  local line="$1"
  echo "$line" | sed -E 's/.*\(([0-9]+)ms\).*/\1/'
}

median3() {
  printf '%s\n%s\n%s\n' "$1" "$2" "$3" | sort -n | sed -n '2p'
}

declare -a V_OUT R_OUT
for r in 1 2 3; do
  V_OUT[$r]="$("$TMP/bench_vela")"
  R_OUT[$r]="$("$TMP/bench_rust")"
done

# Sanity check that all numeric results match between Vela and Rust.
norm_vela="$(echo "${V_OUT[1]}" | sed -E 's/ \([0-9]+ms\)//g')"
norm_rust="$(echo "${R_OUT[1]}" | sed -E 's/ \([0-9]+ms\)//g')"
if [[ "$norm_vela" != "$norm_rust" ]]; then
  echo "ERROR: Output mismatch between Vela and Rust!" >&2
  echo "--- Vela ---" >&2
  echo "$norm_vela" >&2
  echo "--- Rust ---" >&2
  echo "$norm_rust" >&2
  exit 1
fi

echo "=== Results (median of 3 runs, identical outputs verified) ==="
printf "%-14s %10s %10s\n" "Benchmark" "Vela -O3" "Rust -O3"
printf "%-14s %10s %10s\n" "---------" "--------" "--------"

labels=("fib(38)" "primes<200k" "str_200k" "map_50k" "list_500k")
for idx in 1 2 3 4 5; do
  v1="$(extract_ms "$(echo "${V_OUT[1]}" | sed -n "${idx}p")")"
  v2="$(extract_ms "$(echo "${V_OUT[2]}" | sed -n "${idx}p")")"
  v3="$(extract_ms "$(echo "${V_OUT[3]}" | sed -n "${idx}p")")"
  r1="$(extract_ms "$(echo "${R_OUT[1]}" | sed -n "${idx}p")")"
  r2="$(extract_ms "$(echo "${R_OUT[2]}" | sed -n "${idx}p")")"
  r3="$(extract_ms "$(echo "${R_OUT[3]}" | sed -n "${idx}p")")"
  printf "%-14s %8sms %8sms\n" "${labels[$((idx-1))]}" "$(median3 "$v1" "$v2" "$v3")" "$(median3 "$r1" "$r2" "$r3")"
done
printf "%-14s %10s %10s\n" "bin_size" "$VELA_SIZE" "$RUST_SIZE"
