#!/usr/bin/env bash
# The embedder for an eval run: the compose embedder's image, model and
# flags in a short-lived container on a loopback port (the compose one has
# no published port, by design).
#
#   EMBED_GGUF=/path/to/granite-f16.gguf scripts/eval-embedder.sh run CMD...
#   EMBED_GGUF=/path/to/granite-f16.gguf scripts/eval-embedder.sh up
#   scripts/eval-embedder.sh down
#
# run starts the container, runs CMD with ULTRON_EMBED_URL and
# ULTRON_EMBED_MODEL set, removes the container and exits as CMD did. up
# leaves it running and prints the two variables.
# EMBED_PORT is the loopback port (7741); EMBED_CPUS the CPU cap, 1-4 (4).
# The model file must match the sha256 pinned below, else exit 2.
#
# Egress: Docker Desktop publishes no port from an internal network, so
# this container sits on the default bridge and could reach the internet.
# What bounds it is the pinned image digest, the pinned model hash, a
# read-only root, no capabilities and its short life. Run it yourself for
# a private set; the stack's own embedder stays on its internal network.
set -uo pipefail

image=ghcr.io/ggml-org/llama.cpp@sha256:ab99642c0973d2fd4ba23b8ebfd3431b68f3008fcb2ba0273ef26958828b7131
want_sha=13cf906cd8dec39c8885bb98d452e1ded48af8a81be0f14c542075470621c6bc
model=granite-r2-f16-${want_sha:0:8}
name=embtest-eval
port=${EMBED_PORT:-7741}
cpus=${EMBED_CPUS:-4}
url=http://127.0.0.1:$port

down() { docker rm -f "$name" >/dev/null 2>&1; }

up() {
	: "${EMBED_GGUF:?set EMBED_GGUF to the granite f16 model file}"
	[[ "$cpus" =~ ^[1-4]$ ]] || {
		echo "eval-embedder: EMBED_CPUS must be 1-4" >&2
		return 2
	}
	[[ "$port" =~ ^[0-9]+$ ]] || {
		echo "eval-embedder: EMBED_PORT must be a port number" >&2
		return 2
	}
	[[ -f "$EMBED_GGUF" ]] || {
		echo "eval-embedder: no model file at EMBED_GGUF" >&2
		return 2
	}
	local sha dir file
	sha=$(shasum -a 256 "$EMBED_GGUF" | cut -d' ' -f1)
	[[ "$sha" == "$want_sha" ]] || {
		echo "eval-embedder: model sha256 mismatch (want $want_sha)" >&2
		return 2
	}
	dir=$(cd "$(dirname "$EMBED_GGUF")" && pwd -P)
	file=$(basename "$EMBED_GGUF")
	down
	# 768m as in compose: an OOM kills this container, never the stack.
	docker run -d --name "$name" --memory 768m --cpus "$cpus" -p "127.0.0.1:$port:8080" \
		--read-only --cap-drop ALL --security-opt no-new-privileges:true \
		-v "$dir:/models:ro" "$image" \
		-m "/models/$file" --alias "$model" --embeddings --host 0.0.0.0 --port 8080 \
		-np 4 -c 2048 -b 2048 -ub 512 --no-slots -t "$cpus" >/dev/null || return 1
	for _ in $(seq 1 120); do
		curl -fsS "$url/health" >/dev/null 2>&1 && return 0
		sleep 1
	done
	echo "eval-embedder: the server did not come up" >&2
	docker logs --tail 20 "$name" >&2
	down
	return 1
}

case "${1:-}" in
up)
	up || exit $?
	echo "ULTRON_EMBED_URL=$url/v1/embeddings ULTRON_EMBED_MODEL=$model"
	;;
down)
	down
	;;
run)
	shift
	(($# > 0)) || {
		sed -n '2,13p' "$0"
		exit 2
	}
	trap down EXIT
	up || exit $?
	ULTRON_EMBED_URL=$url/v1/embeddings ULTRON_EMBED_MODEL=$model "$@"
	;;
*)
	sed -n '2,13p' "$0"
	exit 2
	;;
esac
