#!/usr/bin/env bash
# check-co2footprint.sh: check, inside the runner image, that a run with an
# nf-co2footprint preset loads exactly the pinned plugin the image carries,
# whatever version the workflow declares, and that the plugin writes its
# files where Conquest's runner uploads them from.
#
# Run it in the image, offline (a plugin Nextflow would fetch fails the
# run), with a writable /workspace, as in a runner pod:
#   docker run --rm --network none -e NXF_OFFLINE=true \
#     --tmpfs /workspace:uid=1000,gid=1000 \
#     -v "$PWD/docker/nf-ga4gh-eoc:/check:ro" \
#     --entrypoint bash <image> /check/check-co2footprint.sh
#
# The workflow's own config declares another version of the plugin
# (WORKFLOW_DECLARES, default 1.0.0, which the image doesn't carry).
# Conquest's config, given with -c as the runner does, declares the
# installed plugins and adds co2footprint.config, the block that Conquest
# renders for a preset (a Go test keeps the two equal). NXF_PLUGINS_ALLOWED
# gets nf-co2footprint, as the runner adds it for a run with a preset.
set -euo pipefail

stop() {
  echo "STOP: $*" >&2
  exit 1
}

plugins_dir=${NXF_PLUGINS_DIR:-${NXF_HOME:-/.nextflow}/plugins}
shopt -s nullglob
installed=()
pinned=""
for d in "$plugins_dir"/*/; do
  name=$(basename "$d")
  [[ $name =~ ^([a-z0-9-]+)-([0-9][0-9A-Za-z.+-]*)$ ]] || stop "unexpected plugin directory $name"
  installed+=("${BASH_REMATCH[1]}@${BASH_REMATCH[2]}")
  [[ ${BASH_REMATCH[1]} == nf-co2footprint ]] && pinned="${BASH_REMATCH[1]}@${BASH_REMATCH[2]}"
done
[[ -n $pinned ]] || stop "the image carries no nf-co2footprint in $plugins_dir"
declared="nf-co2footprint@${WORKFLOW_DECLARES:-1.0.0}"
[[ $declared != "$pinned" ]] || stop "WORKFLOW_DECLARES is the pinned version"

if [[ -n ${NXF_PLUGINS_ALLOWED:-} ]]; then
  export NXF_PLUGINS_ALLOWED="${NXF_PLUGINS_ALLOWED},nf-co2footprint"
fi

out=/workspace/co2footprint
mkdir -p "$out"
work=$(mktemp -d)
cd "$work"
printf "plugins {\n  id '%s'\n}\n" "$declared" >nextflow.config
{
  echo "plugins {"
  for p in "${installed[@]}"; do echo "  id '$p'"; done
  echo "}"
  cat /check/co2footprint.config
} >conquest.config
cat >main.nf <<'EOF'
process CHECK {
  output: stdout
  script: 'echo co2footprint check'
}
workflow {
  CHECK() | view
}
EOF
nextflow -log "$work/nextflow.log" run main.nf -c conquest.config >"$work/run.out" 2>&1 \
  || { cat "$work/run.out" "$work/nextflow.log" >&2; stop "nextflow failed"; }

grep -q "Plugin started ${pinned}\$" "$work/nextflow.log" \
  || { cat "$work/nextflow.log" >&2; stop "$pinned did not start"; }
echo "[ok] started: $pinned"
if grep -q "Plugin started ${declared}\$" "$work/nextflow.log"; then
  stop "the workflow's $declared started"
fi
echo "[ok] not started: $declared"
for f in co2footprint_trace.txt co2footprint_summary.txt co2footprint_report.html co2footprint_data.yaml; do
  [[ -s $out/$f ]] || { ls -la "$out" >&2; cat "$work/run.out" >&2; stop "no $out/$f"; }
  echo "[ok] written: $f"
done
for kv in "location: FI" "pue: 1.4" "machineType: compute cluster"; do
  grep -qF "  $kv" "$out/co2footprint_summary.txt" \
    || { cat "$out/co2footprint_summary.txt" >&2; stop "the summary doesn't say $kv"; }
  echo "[ok] summary: $kv"
done
rm -rf "$work"
