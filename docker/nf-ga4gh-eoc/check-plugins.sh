#!/usr/bin/env bash
# check-plugins.sh: check, inside a Nextflow runner image, that Nextflow
# starts exactly the plugins the image carries and fetches none.
#
# Run it in the image, offline (no network, Nextflow in offline mode,
# which skips its registry lookup at start):
#   docker run --rm --network none -e NXF_OFFLINE=true \
#     -v "$PWD/docker/nf-ga4gh-eoc:/check:ro" \
#     --entrypoint bash <image> /check/check-plugins.sh
# or as in a runner pod: online (Nextflow 25.10 asks the plugin registry
# for metadata at start, and the launcher fetches its framework jar into
# the empty /.nextflow) with empty volumes on /.nextflow and /tmp:
#   docker run --rm --tmpfs /.nextflow:uid=1000,gid=1000 --tmpfs /tmp:uid=1000,gid=1000 \
#     -v "$PWD/docker/nf-ga4gh-eoc:/check:ro" \
#     --entrypoint bash <image> /check/check-plugins.sh
#
# Every plugin installed in NXF_PLUGINS_DIR (default $NXF_HOME/plugins) goes into a config, as the
# runner's platform plugins do; a workflow with one trivial task then runs
# with the local executor. Each plugin must start in exactly its installed version, every
# pin of CONQUEST_NEXTFLOW_PLUGIN_PINS must be one of them, and Nextflow must
# install no other plugin. Offline, a plugin Nextflow would fetch from the
# registry fails the run.
#
# Optional plugins (internal/engine/nextflow, OptionalPlugins), which the
# image carries but its NXF_PLUGINS_ALLOWED leaves out: name them in
# CHECK_OPTIONAL_PLUGINS (comma-separated IDs), and the check adds them to
# NXF_PLUGINS_ALLOWED, as Conquest's runner does where a deployment allows
# them. Without that, Nextflow refuses them.
set -euo pipefail

stop() {
  echo "STOP: $*" >&2
  exit 1
}

plugins_dir=${NXF_PLUGINS_DIR:-${NXF_HOME:-/.nextflow}/plugins}
listing() { (cd "$plugins_dir" && printf '%s ' *); }
shopt -s nullglob
installed=()
for d in "$plugins_dir"/*/; do
  name=$(basename "$d")
  # <id>-<version>, the version starting at the first "-<digit>"
  [[ $name =~ ^([a-z0-9-]+)-([0-9][0-9A-Za-z.+-]*)$ ]] || stop "unexpected plugin directory $name"
  installed+=("${BASH_REMATCH[1]}@${BASH_REMATCH[2]}")
done
((${#installed[@]} > 0)) || stop "no plugins in $plugins_dir"

for pin in ${CONQUEST_NEXTFLOW_PLUGIN_PINS:-}; do
  [[ " ${installed[*]} " == *" $pin "* ]] || stop "pin $pin is not installed (installed: ${installed[*]})"
done

if [[ -n ${CHECK_OPTIONAL_PLUGINS:-} && -n ${NXF_PLUGINS_ALLOWED:-} ]]; then
  export NXF_PLUGINS_ALLOWED="${NXF_PLUGINS_ALLOWED},${CHECK_OPTIONAL_PLUGINS}"
fi

before=$(listing)
work=$(mktemp -d)
cd "$work"
{
  echo "plugins {"
  for p in "${installed[@]}"; do echo "  id '$p'"; done
  echo "}"
} >nextflow.config
# one task: plugins that observe tasks (nf-co2footprint) fail on a run
# without any
cat >main.nf <<'EOF'
process CHECK {
  output: stdout
  script: 'echo plugin check'
}
workflow {
  CHECK() | view
}
EOF
nextflow -log "$work/nextflow.log" run main.nf >"$work/run.out" 2>&1 \
  || { cat "$work/run.out" "$work/nextflow.log" >&2; stop "nextflow failed"; }

for p in "${installed[@]}"; do
  # Literal match at the end of a line: versions contain dots
  awk -v s="Plugin started $p" \
    'substr($0, length($0) - length(s) + 1) == s { f = 1 } END { exit !f }' "$work/nextflow.log" \
    || { cat "$work/nextflow.log" >&2; stop "plugin $p did not start"; }
  echo "[ok] started: $p"
done
started=$(grep -c "Plugin started " "$work/nextflow.log" || true)
((started == ${#installed[@]})) \
  || { grep "Plugin started " "$work/nextflow.log" >&2; stop "$started plugins started, ${#installed[@]} expected"; }
after=$(listing)
[[ $after == "$before" ]] || stop "Nextflow changed the plugins: $after (before: $before)"
rm -rf "$work"
echo "[ok] ${#installed[@]} plugins, pins: ${CONQUEST_NEXTFLOW_PLUGIN_PINS:-none}"
