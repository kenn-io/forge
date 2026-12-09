#!/usr/bin/env bash
# Materialize the complete workflow screenshot set from the tip of the orphan
# docs-assets branch. The managed capture worker publishes only accepted,
# reviewed sets to that branch, so its tip is the reviewed set. Every source is staged and validated
# as one generation before it replaces the ignored local cache.
set -euo pipefail

script_repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo_root="${DOCS_ASSETS_REPO_ROOT:-$script_repo_root}"
manifest="${DOCS_ASSETS_MANIFEST:-$script_repo_root/scripts/docs-assets.txt}"
destination="${DOCS_ASSETS_DESTINATION:-$repo_root/docs/assets/generated}"
remote="${DOCS_ASSETS_REMOTE:-origin}"
branch="docs-assets"
# Vercel builds receive no Git checkout, so they download the branch tip as one
# archive. A single archive keeps the set from mixing two published commits.
archive_url="${DOCS_ASSETS_ARCHIVE_URL:-https://codeload.github.com/kenn-io/forge/tar.gz/refs/heads/$branch}"
use_local_branch="${DOCS_ASSETS_USE_LOCAL_BRANCH:-}"
generation_manifest="$destination/.docs-assets.synced"
generation_ref="$destination/.docs-assets.ref"
placeholder_manifest="$destination/.docs-assets.placeholder"

assets=()
while IFS= read -r asset; do
  [[ -n "$asset" ]] && assets+=("$asset")
done < "$manifest"
if [[ ${#assets[@]} -eq 0 ]]; then
  echo "error: docs asset manifest is empty" >&2
  exit 1
fi

mkdir -p "$(dirname "$destination")"
stage_root="$(mktemp -d "$(dirname "$destination")/.docs-assets-sync.XXXXXX")"
trap 'rm -rf "$stage_root"' EXIT

hash_file() {
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    sha256sum "$1" | awk '{print $1}'
  fi
}

git_ref_has_complete_set() {
  local ref="$1" asset
  for asset in "${assets[@]}"; do
    if ! git -C "$repo_root" cat-file -e "$ref:$asset" 2>/dev/null; then
      missing_asset="$asset"
      return 1
    fi
  done
}

stage_git_ref() {
  local ref="$1" target="$2" asset
  mkdir "$target"
  for asset in "${assets[@]}"; do
    git -C "$repo_root" show "$ref:$asset" > "$target/$asset" 2>/dev/null || return 1
  done
}

validate_staged_assets() {
  local target="$1" asset file
  for asset in "${assets[@]}"; do
    file="$target/$asset"
    if ! grep -Eiq '<svg([[:space:]>])' "$file" \
      || grep -Eiq '<([[:alnum:]_.-]+:)?(script|foreignObject)([[:space:]>])|<\?xml-stylesheet|<!DOCTYPE|[[:space:]]on[[:alpha:]]+[[:space:]]*=|(href|xlink:href)[[:space:]]*=[[:space:]]*["'\'']((https?:)?//|javascript:)' "$file" \
      || { grep -Eio "(href|xlink:href)[[:space:]]*=[[:space:]]*[\"']data:[^\"']*" "$file" \
        | grep -Eiv "^(href|xlink:href)[[:space:]]*=[[:space:]]*[\"']data:image/png;base64,[A-Za-z0-9+/=]+$" >/dev/null; }; then
      echo "error: unsafe SVG in docs asset $asset" >&2
      return 1
    fi
  done
}

cached_generation_is_synced() {
  local expected asset actual
  [[ -f "$generation_manifest" ]] || return 1
  [[ ! -f "$placeholder_manifest" ]] || return 1
  while read -r expected asset; do
    [[ -n "$expected" && -n "$asset" && -f "$destination/$asset" ]] || return 1
    actual="$(hash_file "$destination/$asset")"
    [[ "$actual" == "$expected" ]] || return 1
  done < "$generation_manifest"
  for asset in "${assets[@]}"; do
    grep -q "  $asset$" "$generation_manifest" || return 1
  done
}

stage_cached_assets() {
  local target="$1" asset
  cached_generation_is_synced || return 1
  mkdir "$target"
  for asset in "${assets[@]}"; do
    cp "$destination/$asset" "$target/$asset"
  done
  if [[ -f "$generation_ref" ]]; then
    tr -d '[:space:]' < "$generation_ref"
  fi
  return 0
}

stage_placeholders() {
  local target="$1" asset
  mkdir "$target"
  for asset in "${assets[@]}"; do
    printf '%s\n' \
      '<svg xmlns="http://www.w3.org/2000/svg" width="1600" height="966" viewBox="0 0 1600 966">' \
      '  <rect width="1600" height="966" fill="#0d1420"/>' \
      "  <text x=\"800\" y=\"483\" fill=\"#5f6870\" font-size=\"28\" font-family=\"monospace\" text-anchor=\"middle\">$asset placeholder</text>" \
      '</svg>' > "$target/$asset"
  done
}

# publish_assets SOURCE LABEL COMMIT [placeholder]
publish_assets() {
  local source="$1" label="$2" commit="$3" placeholders="${4:-}" asset digest
  local old_destination="$stage_root/previous"
  if [[ -z "$placeholders" ]]; then
    for asset in "${assets[@]}"; do
      digest="$(hash_file "$source/$asset")"
      printf '%s  %s\n' "$digest" "$asset" >> "$source/.docs-assets.synced"
    done
  else
    touch "$source/.docs-assets.placeholder"
  fi
  if [[ -n "$commit" ]]; then
    printf '%s\n' "$commit" > "$source/.docs-assets.ref"
  fi

  if [[ -e "$destination" ]]; then
    mv "$destination" "$old_destination"
  fi
  if ! mv "$source" "$destination"; then
    [[ -e "$old_destination" ]] && mv "$old_destination" "$destination"
    echo "error: could not publish docs asset generation" >&2
    exit 1
  fi
  rm -rf "$old_destination"
  echo "synced ${#assets[@]} docs assets from $label"
}

publish_git_ref() {
  local ref="$1" label="$2" commit git_stage="$stage_root/git"
  commit="$(git -C "$repo_root" rev-parse --verify "$ref^{commit}")"
  missing_asset=""
  if ! git_ref_has_complete_set "$commit"; then
    echo "error: $label docs asset commit $commit is incomplete; missing $missing_asset" >&2
    exit 1
  fi
  if ! stage_git_ref "$commit" "$git_stage"; then
    echo "error: could not stage the complete $label docs asset commit $commit" >&2
    exit 1
  fi
  validate_staged_assets "$git_stage" || exit 1
  publish_assets "$git_stage" "$label@$commit" "$commit"
  exit 0
}

if git -C "$repo_root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
  # For local testing only: build from an unpublished local docs-assets branch.
  if [[ "$use_local_branch" == "1" || "$use_local_branch" == "true" ]] \
    && git -C "$repo_root" rev-parse --verify --quiet "refs/heads/$branch^{commit}" >/dev/null; then
    publish_git_ref "refs/heads/$branch" "local branch $branch"
  fi
  # Force-fetch the tip so a stale remote-tracking ref is never used.
  if git -C "$repo_root" fetch --force --depth=1 "$remote" \
    "+refs/heads/$branch:refs/remotes/$remote/$branch" >/dev/null 2>&1; then
    publish_git_ref "refs/remotes/$remote/$branch" "$remote/$branch"
  fi
fi

archive="$stage_root/$branch.tar.gz"
if curl -fsSL --max-time 120 -o "$archive" "$archive_url" 2>/dev/null; then
  extracted="$stage_root/extracted"
  mkdir "$extracted"
  if ! tar -xzf "$archive" -C "$extracted"; then
    echo "error: could not extract the $branch archive" >&2
    exit 1
  fi
  archive_roots=("$extracted"/*/)
  if [[ ${#archive_roots[@]} -ne 1 || ! -d "${archive_roots[0]}" ]]; then
    echo "error: the $branch archive must contain exactly one top-level directory" >&2
    exit 1
  fi
  # GitHub and git archive record the archived commit in the pax header.
  archive_commit="$(gzip -dc "$archive" | head -c 1024 | tr -d '\0' \
    | grep -ao 'comment=[0-9a-f]\{40\}' | head -n 1 | cut -d= -f2 || true)"
  archive_stage="$stage_root/archive"
  mkdir "$archive_stage"
  for asset in "${assets[@]}"; do
    if [[ ! -f "${archive_roots[0]}$asset" ]]; then
      echo "error: the $branch archive is incomplete; missing $asset" >&2
      exit 1
    fi
    cp "${archive_roots[0]}$asset" "$archive_stage/$asset"
  done
  validate_staged_assets "$archive_stage" || exit 1
  publish_assets "$archive_stage" "$branch archive@${archive_commit:-unknown commit}" "$archive_commit"
  exit 0
fi

cached_stage="$stage_root/cached"
if cached_commit="$(stage_cached_assets "$cached_stage")"; then
  validate_staged_assets "$cached_stage" || exit 1
  echo "warning: could not reach the $branch branch; keeping the verified local asset set" >&2
  publish_assets "$cached_stage" "verified local cache@${cached_commit:-unknown commit}" "$cached_commit"
  exit 0
fi

if [[ -n "${DOCS_ASSETS_ALLOW_PLACEHOLDER:-}" ]]; then
  placeholder_stage="$stage_root/placeholders"
  stage_placeholders "$placeholder_stage"
  echo "warning: the $branch branch is unavailable; generating placeholder assets" >&2
  publish_assets "$placeholder_stage" "generated placeholders" "" placeholder
  exit 0
fi

echo "error: could not sync the complete docs asset set from the $branch branch" >&2
echo "       and the local cache is missing or stale." >&2
echo "       Publish the complete asset set before building production docs." >&2
exit 1
