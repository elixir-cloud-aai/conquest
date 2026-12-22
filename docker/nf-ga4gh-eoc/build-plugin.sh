#!/usr/bin/env bash
# build-plugin.sh: build an unreleased nf-ga4gh plugin from a pinned recipe,
# inside docker/nf-ga4gh-eoc/Dockerfile. Temporary: see README.md here.
#
# Usage: build-plugin.sh <patch dir> <out dir>
#
# The recipe comes from the environment (the Dockerfile's build arguments,
# named as the pins NF_GA4GH_LOCAL_* of the EOC runbooks):
#   NF_GA4GH_LOCAL_GIT        upstream git URL (https)
#   NF_GA4GH_LOCAL_BASE       full commit to start from
#   NF_GA4GH_LOCAL_MERGES     "<https URL>,<full commit>" entries merged in order
#   NF_GA4GH_LOCAL_UNION      paths where merge conflicts keep both sides
#   NF_GA4GH_LOCAL_PATCHES    patch files of <patch dir>, applied in order
#   NF_GA4GH_LOCAL_TREE       git tree the sources must have after all that
#   NF_GA4GH_LOCAL_VERSION    plugin version, a prerelease such as 1.6.1-eoc.1
#   NF_GA4GH_LOCAL_ZIP_SHA256 SHA-256 the built plugin zip must have
#   NF_GA4GH_LOCAL_TESTS      "true" runs the plugin's unit tests first
#
# Output: <out dir>/nf-ga4gh-<version>.zip, checked against the tree and the
# SHA-256 pins, and unpacked into <out dir>/nf-ga4gh-<version>/ as Nextflow
# installs plugins. Any deviation stops the build.
set -euo pipefail

stop() {
  echo "STOP: $*" >&2
  exit 2
}

(($# == 2)) || stop "usage: build-plugin.sh <patch dir> <out dir>"
patches_dir=$1
out=$2

for p in NF_GA4GH_LOCAL_VERSION NF_GA4GH_LOCAL_GIT NF_GA4GH_LOCAL_BASE NF_GA4GH_LOCAL_TREE NF_GA4GH_LOCAL_ZIP_SHA256; do
  [[ -n ${!p:-} ]] || stop "pin $p is empty"
done
version=$NF_GA4GH_LOCAL_VERSION
# A prerelease version: the plugin registry has none, so Nextflow can't
# fetch another build under this version
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*$ ]] \
  || stop "NF_GA4GH_LOCAL_VERSION '$version' must be a prerelease version such as 1.6.1-eoc.1"
[[ $NF_GA4GH_LOCAL_GIT =~ ^https://[^[:space:]]+$ ]] || stop "NF_GA4GH_LOCAL_GIT is no https URL"
[[ $NF_GA4GH_LOCAL_BASE =~ ^[0-9a-f]{40}$ ]] || stop "NF_GA4GH_LOCAL_BASE is no full commit"
[[ $NF_GA4GH_LOCAL_TREE =~ ^[0-9a-f]{40}$ ]] || stop "NF_GA4GH_LOCAL_TREE is no full tree hash"
[[ $NF_GA4GH_LOCAL_ZIP_SHA256 =~ ^[0-9a-f]{64}$ ]] || stop "NF_GA4GH_LOCAL_ZIP_SHA256 is no SHA-256"
read -ra merges <<<"${NF_GA4GH_LOCAL_MERGES:-}"
for m in "${merges[@]}"; do
  [[ $m =~ ^https://[^,[:space:]]+,[0-9a-f]{40}$ ]] \
    || stop "NF_GA4GH_LOCAL_MERGES entry '$m' is not <https URL>,<full commit>"
done
read -ra patches <<<"${NF_GA4GH_LOCAL_PATCHES:-}"
for p in "${patches[@]}"; do
  [[ $p =~ ^[A-Za-z0-9._-]+\.patch$ ]] || stop "NF_GA4GH_LOCAL_PATCHES entry '$p' is no patch file name"
  [[ -r $patches_dir/$p ]] || stop "patch $p not in $patches_dir"
done
read -ra union <<<"${NF_GA4GH_LOCAL_UNION:-}"
for u in "${union[@]}"; do
  [[ $u =~ ^[A-Za-z0-9._/*-]+$ && $u != /* && $u != *..* ]] || stop "NF_GA4GH_LOCAL_UNION entry '$u' is no relative path"
done

src=$out/src
rm -rf "$src"
mkdir -p "$out"
git init -q "$src"
# The merge commits exist only here: a fixed, unsigned identity
export GIT_AUTHOR_NAME=nf-ga4gh-eoc-build GIT_AUTHOR_EMAIL=nf-ga4gh-eoc-build@invalid
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
fetch() { # <url> <commit>: fetch one commit and check it is the one asked for
  git -C "$src" fetch -q --no-tags "$1" "$2" || stop "can't fetch $2 from $1"
  [[ $(git -C "$src" rev-parse FETCH_HEAD) == "$2" ]] || stop "$1 gave another commit than $2"
}
fetch "$NF_GA4GH_LOCAL_GIT" "$NF_GA4GH_LOCAL_BASE"
git -C "$src" checkout -q --detach FETCH_HEAD
for u in "${union[@]}"; do
  printf '%s merge=union\n' "$u" >>"$src/.git/info/attributes"
done
for m in "${merges[@]}"; do
  url=${m%,*}
  sha=${m##*,}
  fetch "$url" "$sha"
  git -C "$src" merge -q --no-edit --no-ff --no-gpg-sign -m "Merge $sha from $url" "$sha" \
    || stop "merging $sha from $url conflicts outside NF_GA4GH_LOCAL_UNION"
done
for p in "${patches[@]}"; do
  git -C "$src" apply --index "$patches_dir/$p" || stop "patch $p doesn't apply"
done
tree=$(git -C "$src" write-tree)
[[ $tree == "$NF_GA4GH_LOCAL_TREE" ]] \
  || stop "the recipe gives tree $tree, NF_GA4GH_LOCAL_TREE says $NF_GA4GH_LOCAL_TREE"
echo "[ok] sources: tree $tree (base $NF_GA4GH_LOCAL_BASE, ${#merges[@]} merges, ${#patches[@]} patches)"

printf '%s\n' "$version" >"$src/VERSION"
tasks=(assemble)
[[ ${NF_GA4GH_LOCAL_TESTS:-true} == true ]] && tasks=(test assemble)
(cd "$src" && ./gradlew -q --no-daemon "${tasks[@]}") || stop "Gradle failed (${tasks[*]})"

built=$src/build/distributions/nf-ga4gh-$version.zip
[[ -r $built ]] || stop "Gradle built no $built"
sum=$(sha256sum "$built" | cut -d' ' -f1)
[[ $sum == "$NF_GA4GH_LOCAL_ZIP_SHA256" ]] \
  || stop "the plugin's sha256 is $sum, NF_GA4GH_LOCAL_ZIP_SHA256 says $NF_GA4GH_LOCAL_ZIP_SHA256"
zip=$out/nf-ga4gh-$version.zip
cp "$built" "$zip"

# Unpacked as `nextflow plugin install` does: $NXF_HOME/plugins/<id>-<version>/
dir=$out/nf-ga4gh-$version
rm -rf "$dir"
python3 -I -m zipfile -e "$zip" "$dir"
# JAR manifests end their lines with CRLF
tr -d '\r' <"$dir/classes/META-INF/MANIFEST.MF" | grep -qx "Plugin-Version: $version" \
  || stop "$zip is no build of nf-ga4gh $version"
rm -rf "$src"
echo "[ok] nf-ga4gh $version built: $zip (sha256 $sum)"
