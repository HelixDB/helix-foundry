#!/usr/bin/env bash
# Publishes one commit's tested images as the beta (.github/workflows/
# beta-images.yml, which logs in to the registry first):
#   scripts/publish-beta.sh <registry/owner> <commit> <directory of the images>
# Each repository gets its multi-arch image under beta-<12 digits of the
# commit>; :beta moves in all three only once every one of those is there, and
# never back to a commit it has already passed: an older foundry can't run on a
# database a newer one has migrated. GH_TOKEN reads GITHUB_REPOSITORY's history.
set -euo pipefail

owner=${1:?the registry and owner}
commit=${2:?the commit}
images=${3:?the directory of the tested images}
[[ "$commit" =~ ^[0-9a-f]{40}$ ]] || { echo "$commit is not a full commit SHA" >&2; exit 1; }
version="beta-${commit:0:12}"

# retry COMMAND...: five tries, for a registry that is briefly away. Prints what
# the try that worked printed, never a failed one's.
retry() {
  local try output
  for try in 1 2 3 4 5; do
    if output=$("$@"); then
      printf '%s\n' "$output"
      return
    fi
    ((try == 5)) || sleep $((try * 5))
  done
  return 1
}

# The commit :beta holds, or nothing before the first beta.
published() {
  local image
  if ! image=$(docker buildx imagetools inspect "$owner/foundry:beta" --format '{{json .Image}}' 2>&1); then
    [[ "$image" == *"not found"* ]] && return
    echo "$image" >&2
    return 1
  fi
  jq -er '."linux/amd64".config.Labels["org.opencontainers.image.revision"]' <<< "$image"
}

# index REPOSITORY LOCAL_NAME FILE_PREFIX: pushes both architectures' images
# and joins them under $version.
index() {
  local repository="$owner/$1" arch ref digest
  local refs=()
  for arch in amd64 arm64; do
    docker load --input "$images/image-$3$arch.tar.gz"
    ref="$repository:$version-$arch"
    docker tag "$2$arch" "$ref"
    docker push "$ref"
    digest=$(docker buildx imagetools inspect "$ref" --format '{{json .Manifest}}' | jq -er '.digest')
    refs+=("$repository@$digest")
  done
  docker buildx imagetools create --tag "$repository:$version" "${refs[@]}"
  docker buildx imagetools inspect "$repository:$version" --raw |
    jq -e '[.manifests[].platform | .os + "/" + .architecture] | sort == ["linux/amd64", "linux/arm64"]'
}

index foundry foundry:ci- ""
index foundry-site foundry-site:ci-local- local-
index foundry-site-team foundry-site:ci-team- team-

# A re-run of an older commit's workflow publishes that commit alone.
current=$(retry published)
if [[ -n "$current" && "$current" != "$commit" ]]; then
  status=$(retry gh api "repos/$GITHUB_REPOSITORY/compare/$commit...$current" --jq .status)
  if [[ "$status" == ahead ]]; then
    echo ":beta stays at $current, which is newer than $commit"
    exit 0
  fi
fi

for name in foundry foundry-site foundry-site-team; do
  retry docker buildx imagetools create --tag "$owner/$name:beta" "$owner/$name:$version"
done
