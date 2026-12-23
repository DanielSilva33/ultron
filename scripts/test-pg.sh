#!/usr/bin/env bash
# The test Postgres (deploy/test-pg.compose.yaml): utest-pg on 127.0.0.1:5441.
#
#   scripts/test-pg.sh up        start it; makes the password file once
#   scripts/test-pg.sh down      stop and remove the container, keep the volume
#   scripts/test-pg.sh reset     down, drop the volume, up (test data only)
#   scripts/test-pg.sh status    exit 0 only when it is healthy
#   scripts/test-pg.sh reap [H]  drop scratch databases older than H hours (6)
#                                with no session
#   scripts/test-pg.sh canary    run the store's vector operators; exit 1 unless
#                                they answer
#
# UTEST_PG_PASSWORD_FILE  default ~/.config/utest-pg/password; the gate passes
#   the same path as ULTRON_TEST_DATABASE_PASSWORD_FILE. Never a live secret.
# UTEST_PG_CONTAINER      default utest-pg (canary negative controls only)
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
compose_file="$root/deploy/test-pg.compose.yaml"
pw_file="${UTEST_PG_PASSWORD_FILE:-$HOME/.config/utest-pg/password}"
container="${UTEST_PG_CONTAINER:-utest-pg}"
export UTEST_PG_PASSWORD_FILE="$pw_file"

# The password file is created by `up` and deleted by `reset`: refuse one
# inside a live home or one that is the same file as a live secret.
for home in "$HOME/.config/ultron" ${ULTRON_HOME:+"$ULTRON_HOME"}; do
	real_home=$(cd "$home" 2>/dev/null && pwd -P) || continue
	pw_dir=$(cd "$(dirname "$pw_file")" 2>/dev/null && pwd -P) || pw_dir=""
	case "$pw_dir/" in
	"$real_home"/*)
		echo "test-pg: refusing $pw_file: it is inside the live home" >&2
		exit 2
		;;
	esac
	for secret in "$real_home"/pg_*password*; do
		if [[ -e "$secret" && "$pw_file" -ef "$secret" ]]; then
			echo "test-pg: refusing $pw_file: it is a live secret" >&2
			exit 2
		fi
	done
done

case "$container" in
ultron*)
	echo "test-pg: refusing $container: ultron-* containers are the live stack" >&2
	exit 2
	;;
esac

compose() { docker compose -f "$compose_file" "$@"; }
psql_c() { docker exec -i "$container" psql -U ultron -X -q -A -t -v ON_ERROR_STOP=1 "$@"; }

healthy() {
	[[ "$(docker inspect -f '{{.State.Health.Status}}' "$container" 2>/dev/null)" == healthy ]]
}

up() {
	if [[ ! -s "$pw_file" ]]; then
		if docker volume inspect utest-pgdata >/dev/null 2>&1; then
			echo "test-pg: $pw_file is missing but the volume holds a cluster made with it; run: $0 reset" >&2
			exit 1
		fi
		mkdir -p "$(dirname "$pw_file")"
		chmod 700 "$(dirname "$pw_file")"
		(umask 077 && openssl rand -hex 24 >"$pw_file")
	fi
	compose up -d --wait
}

# The server under test must be the test server: reap drops databases.
reap() {
	local hours=${1:-6} names name
	[[ "$hours" =~ ^[0-9]+$ ]] || {
		echo "test-pg: reap wants whole hours, got $hours" >&2
		exit 2
	}
	names=$(psql_c -d ultron -v hours="$hours" <<'SQL'
DO $$ BEGIN
	IF current_setting('cluster_name') <> 'utest-pg' THEN
		RAISE EXCEPTION 'reap: not the test server';
	END IF;
END $$;
SELECT datname FROM pg_database d
WHERE datname ~ '^ultron_(test|eval|canary)_[0-9a-f]{8}$'
	AND (pg_stat_file('base/' || d.oid || '/PG_VERSION')).modification
		< now() - make_interval(hours => :hours)
	AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datid = d.oid)
ORDER BY 1;
SQL
	)
	local n=0
	for name in $names; do
		# No FORCE: a session that arrived since the check keeps its database.
		if psql_c -d ultron -c "DROP DATABASE IF EXISTS $name" 2>/dev/null; then
			n=$((n + 1))
		else
			echo "test-pg: kept $name (in use)"
		fi
	done
	echo "test-pg: reaped $n scratch databases older than ${hours}h"
}

# The operators the store runs (repository/postgres/embedding.go): halfvec
# input, the ::vector cast, cosine distance on vector. Never a halfvec
# distance operator: it SIGILLs the pinned image on the Mac VM.
canary() {
	local name out want
	name="ultron_canary_$(openssl rand -hex 4)"
	psql_c -d postgres -c "CREATE DATABASE $name"
	out=$(psql_c -d "$name" <<'SQL' 2>&1
CREATE EXTENSION vector;
CREATE TABLE e (id int, v halfvec(3));
INSERT INTO e VALUES (1, '[0,1,0]'::halfvec), (2, '[1,0,0]'::halfvec);
SELECT id, round((1 - (v::vector <=> '[1,0,0]'::vector))::numeric, 3)
FROM e ORDER BY v::vector <=> '[1,0,0]'::vector;
SQL
	) || true
	psql_c -d postgres -c "DROP DATABASE IF EXISTS $name WITH (FORCE)" || true
	want=$'2|1.000\n1|0.000'
	if [[ "$out" != "$want" ]]; then
		echo "test-pg: vector canary failed on $container:" >&2
		echo "$out" >&2
		return 1
	fi
	echo "test-pg: vector canary ok (halfvec in, vector <=>)"
}

case "${1:-}" in
up) up ;;
down) compose down ;;
reset)
	compose down -v
	rm -f "$pw_file"
	up
	;;
status)
	if healthy; then
		echo "test-pg: $container healthy on 127.0.0.1:5441"
	else
		echo "test-pg: $container is not running or not healthy; start it with: $0 up" >&2
		exit 1
	fi
	;;
reap)
	shift
	reap "$@"
	;;
canary) canary ;;
*)
	sed -n '2,15p' "$0" >&2
	exit 2
	;;
esac
