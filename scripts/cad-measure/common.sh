#!/usr/bin/env bash
# Shared helpers for the Phase 71 CAD measurement scripts.
#
# Source it:   . scripts/cad-measure/common.sh
# or run it:   scripts/cad-measure/common.sh tag   OCP VARIANT
#              scripts/cad-measure/common.sh build OCP VARIANT
# The tag goes to stdout, build logs to stderr.

CAD_REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
export CAD_CACHE_DIR="${OCTOCONV_CAD_CACHE:-$HOME/.cache/octoconv/cad-corpus}"
export CAD_PRIVATE_DIR="${OCTOCONV_CAD_PRIVATE_CORPUS:-}"
CAD_CORPUS_ROOT="$CAD_REPO_ROOT/internal/convert/testdata/cad"
CAD_CORPUS_GROUPS="public synthetic"

cad_log() { echo "$*" >&2; }

# Reproduce the historical measurement inputs offline. Core no longer owns
# the production worker's lockfiles. The independent hashes are from the
# matching worker files in commit 7ac3877f, before the worker was extracted.
cad_measurement_locks() {
  local dir=$1 source="$CAD_REPO_ROOT/scripts/cad-measure"
  awk '/^[A-Za-z0-9_.-]+==/{keep = ($0 !~ /^numpy==/)} keep' \
    "$source/requirements-common.txt" > "$dir/requirements-dxf.txt"
  {
    awk '/^[A-Za-z0-9_.-]+==/{keep = ($0 ~ /^numpy==/)} keep' "$source/requirements-common.txt"
    cat "$source/requirements-ocp-8.0.1.1.0.txt"
  } > "$dir/requirements-mesh.txt"
  (cd "$dir" && shasum -a 256 --check --quiet "$source/measurement-locks.sha256")
}

cad_corpus_walk() {
  local dir=$1 phys root g out
  shift
  phys=$(cd "$dir" 2>/dev/null && pwd -P) || { cad_log "error: corpus directory $dir is missing"; return 1; }
  root=$(cd "$CAD_CORPUS_ROOT" 2>/dev/null && pwd -P) || root=""
  local -a starts=("$phys")
  if [ -n "$root" ] && [ "$phys" = "$root" ]; then
    starts=()
    for g in $CAD_CORPUS_GROUPS; do
      [ -d "$phys/$g" ] || { cad_log "error: the corpus root has no $g/ directory"; return 1; }
      starts+=("$phys/$g")
    done
  fi
  out=$(find "${starts[@]}" -type f ! -path '*/reject/*' "$@") || { cad_log "error: cannot walk $phys"; return 1; }
  [ -n "$out" ] || return 0
  printf '%s\n' "$out" | CAD_WALK_PREFIX="$phys/" awk '
    BEGIN { p = ENVIRON["CAD_WALK_PREFIX"]; n = length(p) }
    substr($0, 1, n) == p { print substr($0, n + 1); next }
    { bad = 1 }
    END { exit bad }' | LC_ALL=C sort
}

cad_corpus_files() {
  cad_corpus_walk "$1" ! -name '*.md'
}

cad_corpus_cad_files() {
  cad_corpus_walk "$1" \( -iname '*.step' -o -iname '*.stp' -o -iname '*.iges' -o -iname '*.igs' \
    -o -iname '*.stl' -o -iname '*.dxf' \)
}

cad_inputs_hash() {
  (
    cd "$CAD_REPO_ROOT"
    {
      ls Dockerfile.cad-measure
      ls scripts/cad-measure/requirements-*.txt
      ls scripts/cad-measure/*.py
      if [ -f scripts/cad-measure/vtk-keeplist.txt ]; then ls scripts/cad-measure/vtk-keeplist.txt; fi
      if [ -d scripts/cad-measure/negative ]; then find scripts/cad-measure/negative -type f; fi
    } | LC_ALL=C sort | while IFS= read -r f; do
      printf '%s  %s\n' "$(shasum -a 256 "$f" | awk '{print $1}')" "$f"
    done | shasum -a 256 | cut -c1-12
  )
}

cad_image_tag() {
  local ocp=$1 variant=$2
  printf 'octoconv-cad-measure:ocp%s-%s-%s' "$ocp" "$variant" "$(cad_inputs_hash)"
}

cad_variant_stage() {
  case "$1" in
    full) echo venv ;;
    pruned) echo venv-pruned ;;
    *) cad_log "error: unknown variant '$1' (full or pruned)"; return 64 ;;
  esac
}

cad_build_image() {
  local ocp=$1 variant=$2 tag stage venv_stage
  venv_stage=$(cad_variant_stage "$variant") || exit 64
  tag=$(cad_image_tag "$ocp" "$variant")
  if docker image inspect "$tag" >/dev/null 2>&1; then
    printf '%s\n' "$tag"
    return 0
  fi
  stage=$(mktemp -d "${TMPDIR:-/tmp}/cad-build.XXXXXX")
  mkdir -p "$stage/scripts/cad-measure"
  cp "$CAD_REPO_ROOT/Dockerfile.cad-measure" "$stage/"
  cp "$CAD_REPO_ROOT"/scripts/cad-measure/requirements-*.txt "$CAD_REPO_ROOT"/scripts/cad-measure/*.py \
    "$stage/scripts/cad-measure/"
  if [ -f "$CAD_REPO_ROOT/scripts/cad-measure/vtk-keeplist.txt" ]; then
    cp "$CAD_REPO_ROOT/scripts/cad-measure/vtk-keeplist.txt" "$stage/scripts/cad-measure/"
  fi
  cad_log "building $tag"
  if ! docker build -f "$stage/Dockerfile.cad-measure" --build-arg "OCP_VERSION=$ocp" \
       --build-arg "VENV_STAGE=$venv_stage" -t "$tag" "$stage" >&2; then
    rm -rf "$stage"
    cad_log "error: image build failed"
    return 1
  fi
  rm -rf "$stage"
  printf '%s\n' "$tag"
}

cad_require_native() {
  local tag=$1 image_arch server_arch
  image_arch=$(docker image inspect "$tag" --format '{{.Architecture}}')
  server_arch=$(docker version --format '{{.Server.Arch}}')
  if [ -z "$image_arch" ] || [ "$image_arch" != "$server_arch" ]; then
    cad_log "emulated: not a measurement ($tag is '$image_arch' on a '$server_arch' server)"
    return 1
  fi
}

cad_evidence_header() {
  local tag=$1 cpus=$2 memory=$3 inner
  inner='
    printf "HDR,kernel=%s\n" "$(uname -r)"
    printf "HDR,python=%s\n" "$(/opt/venv/bin/python --version 2>&1)"
    /opt/venv/bin/python -I -B - <<PY
import importlib.metadata as m
for k, p in (("ocp", "cadquery-ocp-novtk"), ("vtk", "vtk"), ("ezdxf", "ezdxf")):
    print("HDR,%s=%s" % (k, m.version(p)))
PY
    printf "HDR,mesa=%s\n" "$(dpkg-query -W -f="\${Version}" libosmesa6)"
    printf "HDR,rsvg=%s\n" "$(rsvg-convert --version 2>&1 | head -n 1)"
  '
  printf 'HDR,date_utc=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  printf 'HDR,server_arch=%s\n' "$(docker version --format '{{.Server.Arch}}')"
  printf 'HDR,image=%s\n' "$tag"
  printf 'HDR,image_id=%s\n' "$(docker image inspect "$tag" --format '{{.Id}}')"
  docker run --rm --network none --entrypoint sh "$tag" -c "$inner"
  printf 'HDR,cpus=%s\n' "$cpus"
  printf 'HDR,memory=%s\n' "$memory"
  printf 'HDR,host_noise=%s\n' "$(docker ps -q | wc -l | tr -d ' ')"
  printf 'HDR,go=%s\n' "$(go version 2>/dev/null || echo na)"
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  case "${1:-}" in
    tag)   [ $# -eq 3 ] || { echo "usage: $0 tag OCP VARIANT" >&2; exit 64; }
           cad_variant_stage "$3" >/dev/null || exit 64
           cad_image_tag "$2" "$3"; echo ;;
    build) [ $# -eq 3 ] || { echo "usage: $0 build OCP VARIANT" >&2; exit 64; }
           command -v docker >/dev/null || { echo "error: docker is required" >&2; exit 69; }
           cad_build_image "$2" "$3" ;;
    *)     echo "usage: $0 {tag|build} OCP VARIANT" >&2; exit 64 ;;
  esac
fi
