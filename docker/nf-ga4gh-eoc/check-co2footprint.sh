#!/usr/bin/env bash
# check-co2footprint.sh: check, inside the runner image, how runs get
# nf-co2footprint with Conquest's generated config:
#   - a run with a preset loads exactly the pinned plugin that the image
#     carries, whether the workflow's config declares another version or
#     none, and the plugin writes its files under /workspace/co2footprint
#     with the preset's values;
#   - a run without a preset doesn't load the plugin, even when the
#     workflow's config declares the pinned version.
#
# Run it in the image, offline (a plugin Nextflow would fetch fails the
# run), with a writable /workspace, as in a runner pod:
#   docker run --rm --network none -e NXF_OFFLINE=true \
#     --tmpfs /workspace:uid=1000,gid=1000 \
#     -v "$PWD/docker/nf-ga4gh-eoc:/check:ro" \
#     --entrypoint bash <image> /check/check-co2footprint.sh
#
# Conquest's config, given with -c as the runner does, declares the
# installed plugins other than nf-co2footprint (a superset of Conquest's
# platform plugins where the image carries more; harmless for this
# check) and, for a preset, the pinned nf-co2footprint and
# co2footprint.config, the block that Conquest renders for the preset
# FI / 1.4 / compute cluster (a Go test keeps the two equal).
# NXF_PLUGINS_ALLOWED gets nf-co2footprint only for a run with a preset, as
# the runner does.
set -euo pipefail

stop() {
  echo "STOP: $*" >&2
  exit 1
}

plugins_dir=${NXF_PLUGINS_DIR:-${NXF_HOME:-/.nextflow}/plugins}
shopt -s nullglob
platform=()
pinned=""
for d in "$plugins_dir"/*/; do
  name=$(basename "$d")
  [[ $name =~ ^([a-z0-9-]+)-([0-9][0-9A-Za-z.+-]*)$ ]] || stop "unexpected plugin directory $name"
  if [[ ${BASH_REMATCH[1]} == nf-co2footprint ]]; then
    pinned="${BASH_REMATCH[1]}@${BASH_REMATCH[2]}"
  else
    platform+=("${BASH_REMATCH[1]}@${BASH_REMATCH[2]}")
  fi
done
[[ -n $pinned ]] || stop "the image carries no nf-co2footprint in $plugins_dir"
other="nf-co2footprint@${WORKFLOW_DECLARES:-1.0.0}"
[[ $other != "$pinned" ]] || stop "WORKFLOW_DECLARES is the pinned version"
allowed=${NXF_PLUGINS_ALLOWED:-}

out=/workspace/co2footprint
files=(co2footprint_trace.txt co2footprint_summary.txt co2footprint_report.html co2footprint_data.yaml)

# run_case NAME WORKFLOW_PLUGIN PRESET: WORKFLOW_PLUGIN is what the
# workflow's config declares (empty: no plugins block); PRESET yes or no.
# Leaves the Nextflow log in $work/nextflow.log.
run_case() {
  local name=$1 declared=$2 preset=$3
  echo "== $name"
  rm -rf "$out"
  mkdir -p "$out"
  work=$(mktemp -d)
  if [[ -n $declared ]]; then
    printf "plugins {\n  id '%s'\n}\n" "$declared" >"$work/nextflow.config"
  else
    : >"$work/nextflow.config"
  fi
  {
    echo "plugins {"
    for p in "${platform[@]}"; do echo "  id '$p'"; done
    if [[ $preset == yes ]]; then echo "  id '$pinned'"; fi
    echo "}"
    if [[ $preset == yes ]]; then cat /check/co2footprint.config; fi
  } >"$work/conquest.config"
  cat >"$work/main.nf" <<'EOF'
process CHECK {
  output: stdout
  script: 'echo co2footprint check'
}
workflow {
  CHECK() | view
}
EOF
  local run_allowed=$allowed
  if [[ $preset == yes && -n $allowed ]]; then
    run_allowed="${allowed},nf-co2footprint"
  fi
  # an empty NXF_PLUGINS_ALLOWED allows no plugin: leave it unset then
  local -a allow_env=(env -u NXF_PLUGINS_ALLOWED)
  if [[ -n $run_allowed ]]; then allow_env=(env "NXF_PLUGINS_ALLOWED=$run_allowed"); fi
  (cd "$work" && "${allow_env[@]}" nextflow -log "$work/nextflow.log" run main.nf -c conquest.config) >"$work/run.out" 2>&1 \
    || { cat "$work/run.out" "$work/nextflow.log" >&2; stop "$name: nextflow failed"; }
}

check_preset_run() {
  grep -q "Plugin started ${pinned}\$" "$work/nextflow.log" \
    || { cat "$work/nextflow.log" >&2; stop "$pinned did not start"; }
  echo "[ok] started: $pinned"
  if grep "Plugin started nf-co2footprint@" "$work/nextflow.log" | grep -vq "Plugin started ${pinned}\$"; then
    stop "another nf-co2footprint version started"
  fi
  echo "[ok] no other nf-co2footprint version started"
  for f in "${files[@]}"; do
    [[ -s $out/$f ]] || { ls -la "$out" >&2; cat "$work/run.out" >&2; stop "no $out/$f"; }
    echo "[ok] written: $f"
  done
  for kv in "location: FI" "pue: 1.4" "machineType: compute cluster"; do
    grep -qF "  $kv" "$out/co2footprint_summary.txt" \
      || { cat "$out/co2footprint_summary.txt" >&2; stop "the summary doesn't say $kv"; }
    echo "[ok] summary: $kv"
  done
  rm -rf "$work"
}

run_case "preset, workflow declares $other" "$other" yes
check_preset_run
run_case "preset, workflow declares no plugins" "" yes
check_preset_run

run_case "no preset, workflow declares $pinned" "$pinned" no
if grep -q "Plugin started nf-co2footprint@" "$work/nextflow.log"; then
  stop "nf-co2footprint started without a preset"
fi
echo "[ok] not started without a preset"
for f in "${files[@]}"; do
  [[ ! -e $out/$f ]] || stop "$out/$f written without a preset"
done
echo "[ok] no files without a preset"
rm -rf "$work"
