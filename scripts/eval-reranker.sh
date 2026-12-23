#!/usr/bin/env bash
# A reranker for an eval run: the pinned llama.cpp server with one of the
# candidate cross-encoders, in a short-lived container on a loopback port.
#
#   RERANK_GGUF=/path/to/model-f16.gguf scripts/eval-reranker.sh run CMD...
#   RERANK_GGUF=/path/to/model-f16.gguf scripts/eval-reranker.sh up
#   scripts/eval-reranker.sh down
#
# run starts the container, runs CMD with ULTRON_RERANK_URL and
# ULTRON_RERANK_MODEL set, removes the container and exits as CMD did. up
# leaves it running and prints the two variables; an up that fails or is
# interrupted removes it. One container at a time: a second start is
# refused with exit 1 and leaves the first alone.
# RERANK_PORT is the loopback port (7742); RERANK_CPUS the CPU cap, 1-4 (4).
# The model is told by its sha256: a file that matches no hash below is
# refused with exit 2.
#
# The candidates, both Apache-2.0 and converted to f16 GGUF from
# the publisher's safetensors with this image's own converter:
#   mmarco-minilm    cross-encoder/mmarco-mMiniLMv2-L12-H384-v1 @1427fd65,
#                    118M weights, 14 languages (en, pt, es, ...), 243 MB,
#                    512 tokens of query and passage.
#   bge-reranker-m3  BAAI/bge-reranker-v2-m3 @953dc6f6, 568M weights,
#                    100+ languages, 1.16 GB, run at 1024 tokens.
#
# Egress: as scripts/eval-embedder.sh says, this container is on the
# default bridge. What bounds it is the pinned image digest, the pinned
# model hash, a read-only root, no capabilities and its short life.
set -uo pipefail

image=ghcr.io/ggml-org/llama.cpp@sha256:ab99642c0973d2fd4ba23b8ebfd3431b68f3008fcb2ba0273ef26958828b7131
name=embtest-rerank
port=${RERANK_PORT:-7742}
cpus=${RERANK_CPUS:-4}
url=http://127.0.0.1:$port
model=

started= # set once the container is this run's to remove

down() { docker rm -f "$name" >/dev/null 2>&1; }
cleanup() { [[ -z "$started" ]] || down; }

up() {
	: "${RERANK_GGUF:?set RERANK_GGUF to a candidate model file}"
	[[ "$cpus" =~ ^[1-4]$ ]] || {
		echo "eval-reranker: RERANK_CPUS must be 1-4" >&2
		return 2
	}
	[[ "$port" =~ ^[0-9]+$ ]] || {
		echo "eval-reranker: RERANK_PORT must be a port number" >&2
		return 2
	}
	[[ -f "$RERANK_GGUF" ]] || {
		echo "eval-reranker: no model file at RERANK_GGUF" >&2
		return 2
	}
	local sha dir file memory window
	sha=$(shasum -a 256 "$RERANK_GGUF" | cut -d' ' -f1)
	# window: -c is shared by the 4 slots, -ub is the most tokens of one
	# query and passage. memory: an OOM kills this container only.
	case "$sha" in
	81fbeaea6735e33bc0395e0c08beeeb3f84b222a374db674fbb83ae68cfeafd9)
		model=mmarco-minilm-f16-${sha:0:8} memory=768m window="-c 2048 -b 2048 -ub 512"
		;;
	08dc8a17b4c77a2dc35b7cbebd78c6bb5299ddd2016730db5a889acaa4968070)
		model=bge-reranker-m3-f16-${sha:0:8} memory=3g window="-c 4096 -b 4096 -ub 1024"
		;;
	*)
		echo "eval-reranker: the model's sha256 is not a pinned candidate" >&2
		return 2
		;;
	esac
	dir=$(cd "$(dirname "$RERANK_GGUF")" && pwd -P)
	file=$(basename "$RERANK_GGUF")
	if [[ "$(docker container inspect -f '{{.State.Running}}' "$name" 2>/dev/null)" == true ]]; then
		echo "eval-reranker: $name is already running: wait for its run, or remove it with $0 down" >&2
		return 1
	fi
	down # a stopped leftover
	started=1
	# shellcheck disable=SC2086
	docker run -d --name "$name" --memory "$memory" --cpus "$cpus" --pids-limit 256 -p "127.0.0.1:$port:8080" \
		--read-only --cap-drop ALL --security-opt no-new-privileges:true \
		-v "$dir:/models:ro" "$image" \
		-m "/models/$file" --alias "$model" --reranking --host 0.0.0.0 --port 8080 \
		-np 4 $window --no-slots -t "$cpus" >/dev/null || return 1
	for _ in $(seq 1 120); do
		curl -fsS "$url/health" >/dev/null 2>&1 && return 0
		sleep 1
	done
	echo "eval-reranker: the server did not come up" >&2
	docker logs --tail 20 "$name" >&2
	return 1
}

case "${1:-}" in
up)
	trap cleanup EXIT
	up || exit $?
	trap - EXIT
	echo "ULTRON_RERANK_URL=$url/v1/rerank ULTRON_RERANK_MODEL=$model"
	;;
down)
	down
	;;
run)
	shift
	(($# > 0)) || {
		sed -n '2,16p' "$0"
		exit 2
	}
	trap cleanup EXIT
	up || exit $?
	ULTRON_RERANK_URL=$url/v1/rerank ULTRON_RERANK_MODEL=$model "$@"
	;;
*)
	sed -n '2,16p' "$0"
	exit 2
	;;
esac
