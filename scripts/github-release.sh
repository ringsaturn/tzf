#!/usr/bin/env bash
# Creates the GitHub Release for an existing version tag.
#
#   scripts/github-release.sh v2.3.1
#   DRY_RUN=1 scripts/github-release.sh v2.3.1   # print the plan, create nothing
#
# The release notes are the message of the annotated tag followed by the list
# of merged pull requests GitHub generates for the range since the previous
# tag. A tag with a pre-release suffix (v2.4.0-beta.1) becomes a pre-release.
# Only the highest stable version is marked "Latest", so a tag on the v1
# branch does not take the mark from the v2 line.
#
# Needs the full tag list and the tag objects in the local clone
# (`git fetch --force --tags`), and `gh` authenticated with write access to
# the repository's contents. The release workflow runs it on every pushed
# `v*` tag; running it again for a tag that has a release changes nothing.
set -euo pipefail

tag="${1:?usage: github-release.sh <tag>}"
repo="${GITHUB_REPOSITORY:-ringsaturn/tzf}"
dry_run="${DRY_RUN:-}"

if [[ ! "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "error: '$tag' is not a version tag (vX.Y.Z or vX.Y.Z-suffix)" >&2
  exit 1
fi
if ! git rev-parse -q --verify "refs/tags/$tag" >/dev/null; then
  echo "error: tag '$tag' does not exist in this clone" >&2
  exit 1
fi

# All version tags in ascending order. With versionsort.suffix a pre-release
# sorts before its release (v2.4.0-beta.1 < v2.4.0); git's default order puts
# it after.
all_tags() {
  git -c versionsort.suffix=- tag --list 'v[0-9]*' --sort=v:refname
}

prerelease=false
[[ "$tag" == *-* ]] && prerelease=true

# The previous tag is the nearest lower version. A stable release skips
# pre-releases, so its notes cover everything since the last stable release.
previous=""
while read -r t; do
  [[ "$t" == "$tag" ]] && break
  if [[ "$prerelease" == false && "$t" == *-* ]]; then
    continue
  fi
  previous="$t"
done < <(all_tags)

highest_stable="$(all_tags | grep -v -e '-' | tail -n 1 || true)"
latest=false
[[ "$prerelease" == false && "$tag" == "$highest_stable" ]] && latest=true

notes="$(mktemp)"
trap 'rm -f "$notes"' EXIT

# The message of an annotated tag opens the notes. A lightweight tag has no
# message of its own (git would print the commit's), and a message that only
# repeats the tag name adds nothing.
if [[ "$(git cat-file -t "refs/tags/$tag")" == "tag" ]]; then
  subject="$(git for-each-ref --format='%(contents:subject)' "refs/tags/$tag")"
  body="$(git for-each-ref --format='%(contents:body)' "refs/tags/$tag")"
  subject="${subject#"$tag"}"
  subject="${subject#:}"
  subject="${subject# }"
  if [[ -n "$subject" ]]; then
    printf '%s\n\n' "$subject" >>"$notes"
  fi
  if [[ -n "$body" ]]; then
    printf '%s\n\n' "$body" >>"$notes"
  fi
fi

generate=(gh api "repos/$repo/releases/generate-notes" -f "tag_name=$tag")
if [[ -n "$previous" ]]; then
  generate+=(-f "previous_tag_name=$previous")
fi
"${generate[@]}" --jq .body >>"$notes"

echo "tag=$tag previous=${previous:-none} prerelease=$prerelease latest=$latest"

if [[ -n "$dry_run" ]]; then
  echo "--- notes ---"
  cat "$notes"
  exit 0
fi

if gh release view "$tag" --repo "$repo" >/dev/null 2>&1; then
  echo "release $tag exists, nothing to do"
  exit 0
fi

create=(gh release create "$tag" --repo "$repo" --title "$tag"
  --notes-file "$notes" --verify-tag "--latest=$latest")
if [[ "$prerelease" == true ]]; then
  create+=(--prerelease)
fi
"${create[@]}"
