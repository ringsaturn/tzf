#!/usr/bin/env bash
# Runs the data pipeline on several upstream boundary releases and applies
# the same gates to each: the coverage gate (no point of the world outside
# every polygon, cmd/checkcoverage) and source parity of the built files
# (internal/cmd/embedcompare). A change to the simplifier or to any other
# pipeline stage is checked against more than the one release the default
# build uses.
#
#   scripts/backtest.sh                 # the 5 most recent releases
#   scripts/backtest.sh 2026f 2026d     # the releases named
#   scripts/backtest.sh --list 3        # print the 3 most recent as JSON
#
# Each release is built in tmp/backtest/<version> (BACKTEST_DIR overrides
# the parent). The directory is removed when the release passes; set
# BACKTEST_KEEP=1 to keep it. Nothing is written to ../tzf-dist.
set -euo pipefail
cd "$(dirname "$0")/.."

RELEASES_API=https://api.github.com/repos/evansiroky/timezone-boundary-builder/releases
ARCHIVE=timezones-with-oceans.geojson.zip

# Prints the most recent $1 published releases that carry the archive, as a
# JSON array, newest first.
latest_versions() {
  # GITHUB_TOKEN, when set, only raises the API rate limit.
  local auth=()
  if [ -n "${GITHUB_TOKEN:-}" ]; then
    auth=(-H "Authorization: Bearer $GITHUB_TOKEN")
  fi
  # ${auth[@]+...}: bash before 4.4 treats an empty array as unset.
  curl -sfL ${auth[@]+"${auth[@]}"} "$RELEASES_API?per_page=30" | python3 -c '
import json, sys
count, archive = int(sys.argv[1]), sys.argv[2]
versions = [
    release["tag_name"]
    for release in json.load(sys.stdin)
    if not release["draft"] and not release["prerelease"]
    and any(asset["name"] == archive for asset in release["assets"])
]
if len(versions) < count:
    sys.exit(f"only {len(versions)} releases found, {count} wanted")
print(json.dumps(versions[:count]))
' "$1" "$ARCHIVE"
}

if [ "${1:-}" = "--list" ]; then
  latest_versions "${2:-5}"
  exit 0
fi

if [ "$#" -eq 0 ]; then
  LATEST=$(latest_versions 5 | python3 -c 'import json, sys; print(" ".join(json.load(sys.stdin)))')
  read -r -a VERSIONS <<< "$LATEST"
  set -- "${VERSIONS[@]}"
fi

ROOT="${BACKTEST_DIR:-tmp/backtest}"
SUMMARY="${GITHUB_STEP_SUMMARY:-/dev/null}"

for VERSION in "$@"; do
  case "$VERSION" in
    *[!0-9a-z]*) echo "error: unexpected release name '$VERSION'" >&2; exit 2 ;;
  esac
  DIR="$ROOT/$VERSION"
  WORK="$DIR/work"
  DIST="$DIR/dist"
  mkdir -p "$WORK" "$DIST"
  LOG="$DIR/build.log"
  echo "== backtest $VERSION"

  # Build, including the coverage gate on lite.tzb and full.tzb.
  TBB_VERSION="$VERSION" WORK_DIR="$WORK" DIST_DIR="$DIST" \
    ./scripts/build-tzf-dist-dev.sh 2>&1 | tee "$LOG"

  # Source parity of the built files.
  D="$WORK"/combined-with-oceans
  go run ./internal/cmd/embedcompare \
    -preindex "$D".topology.preindex.gob \
    -tzm "$DIST"/lite.tzm \
    "$D".topology.compress.topo.gob "$DIST"/lite.tzb
  go run ./internal/cmd/embedcompare -deep-only \
    "$D".compress.topo.gob "$DIST"/full.tzb

  {
    echo "### TBB $VERSION"
    echo
    echo '```'
    grep -E '^(topology_rings|topology_points):' "$LOG" || true
    # The build runs the gate on lite.tzb, then on full.tzb.
    grep -E '^coverage:' "$LOG" | paste -d' ' <(printf 'lite.tzb\nfull.tzb\n') - || true
    (cd "$DIST" && wc -c lite.tzb lite.tzm full.tzb | grep -v total)
    echo '```'
    echo
  } | tee -a "$SUMMARY"

  if [ "${BACKTEST_KEEP:-}" != 1 ]; then
    rm -rf "$DIR"
  fi
done
echo "backtest passed: $*"
