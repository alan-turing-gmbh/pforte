#!/bin/sh
# Runs llama.cpp (llama-server with Vulkan) in Docker for the Pforte: without
# network, on a Unix socket only this user can reach. The container keeps
# running when the Pforte restarts.
#
#   llama.sh start MODEL-ID LLAMA-ARGS…   start llama-server with these arguments
#   llama.sh stop                         stop it (no error when nothing runs)
#   llama.sh alive                        exit 0 while the container runs
#   llama.sh logs                         its last lines
#
# PFORTE_MODELS is the directory with the GGUF files (default ~/models); the
# container sees it as /models. PFORTE_RUN is where the socket goes.
#
# --verbose and --log-prompts-dir are refused: they write the requests, and so
# the texts of your clients, into the log or into files.
#
# --memory keeps the file cache of the container small. llama.cpp reads a
# model through it while the weights go to the GPU; on unified memory both
# together may not fit. The memory of the GPU does not count here.
set -eu

# pinned: ghcr.io/ggml-org/llama.cpp:server-vulkan-b13119
image="${PFORTE_LLAMA_IMAGE:-ghcr.io/ggml-org/llama.cpp@sha256:3056c94574162f99d1d7e77f49366575bed481388d0ef56348e9b7409597dd4f}"
models="${PFORTE_MODELS:-$HOME/models}"
run="${PFORTE_RUN:-$HOME/.local/share/pforte/run}"
server=pforte-llama

case "${1:-}" in
start)
  [ $# -ge 2 ] || { echo "usage: llama.sh start MODEL-ID LLAMA-ARGS…" >&2; exit 2; }
  model=$2
  shift 2
  for arg in "$@"; do
    case "$arg" in
    -v | --verbose | --log-verbose | -lv | --verbosity | --log-verbosity | --log-prompts-dir)
      echo "llama.sh: $arg can write the requests down; refused" >&2
      exit 2
      ;;
    esac
  done
  [ -d "$models" ] || { echo "llama.sh: no directory $models (set PFORTE_MODELS)" >&2; exit 2; }
  mkdir -p "$run"
  chmod 700 "$run"
  rm -f "$run/llama.sock"
  # the groups that may use the GPU have other numbers on every machine
  groups=""
  for g in video render; do
    gid=$(getent group "$g" | cut -d: -f3)
    [ -z "$gid" ] || groups="$groups --group-add $gid"
  done
  # shellcheck disable=SC2086 # $groups is a list of options
  docker run -d --name "$server" --label pforte=llama --label "pforte.model=$model" \
    --network none --security-opt no-new-privileges --cap-drop ALL \
    --device /dev/dri $groups \
    --user "$(id -u):$(id -g)" --read-only --tmpfs /tmp --no-healthcheck \
    --memory 8g --memory-swap 8g \
    --mount "type=bind,src=$models,dst=/models,readonly" \
    --mount "type=bind,src=$run,dst=/run/pforte-model" \
    "$image" "$@" --alias "$model" --host /run/pforte-model/llama.sock >/dev/null
  ;;
stop)
  docker rm -f "$server" >/dev/null 2>&1 || true
  rm -f "$run/llama.sock"
  ;;
alive)
  [ "$(docker inspect -f '{{.State.Running}}' "$server" 2>/dev/null)" = true ]
  ;;
logs)
  docker logs --tail 40 "$server" 2>&1
  ;;
*)
  echo "usage: llama.sh start MODEL-ID LLAMA-ARGS… | stop | alive | logs" >&2
  exit 2
  ;;
esac
