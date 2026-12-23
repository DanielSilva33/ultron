#!/usr/bin/env bash
# The first install as somebody new does it: a fresh clone, an empty HOME and
# the README's own commands, then a recorded session, a task, a search and the
# uninstall, and a look at what is left.
#
#   scripts/first-install.sh --plan      what it would do; changes nothing
#   scripts/first-install.sh             the whole path
#   scripts/first-install.sh --measure   and memory, CPU and disk after TRIAL_IDLE seconds (600)
#   scripts/first-install.sh --cases     what a person reads on a Mac that is not ready; builds no image
#
# It runs beside another Ultron: its own project name, ports, subnet, volume,
# containers and service label. It refuses to start when one of them is in
# use, deletes only those, by name, and its temp folder. Of every other Ultron
# on this Mac it asks Docker and launchd alone, before and after, and says
# what changed. It leaves the image of Postgres, and --cases builds with your
# own Go caches. README_FILE is the text it follows.
set -euo pipefail

cd "${FIRST_INSTALL_REPO:-$(dirname "$0")/..}"
repo=$PWD
project=${TRIAL_PROJECT:-trialhome}
port=${TRIAL_PORT:-7790}
pg_port=${TRIAL_PG_PORT:-5490}
subnet=${TRIAL_SUBNET:-10.221.0.16/28}
idle=${TRIAL_IDLE:-600}
readme=${README_FILE:-README.md}
builder="$project-builder"
label="dev.ultron-$project"
build_mb=${TRIAL_BUILD_MB:-1000} # free in Docker's machine; the builder takes at most 200 less
login=$HOME
mode=run measure=0
for a in "$@"; do
  case "$a" in
    --plan) mode=plan ;;
    --cases) mode=cases ;;
    --measure) measure=1 ;;
    *) echo "usage: scripts/first-install.sh [--plan | --cases | --measure]" >&2; exit 2 ;;
  esac
done
[[ $project =~ ^[a-z0-9]+(-[a-z0-9]+)*$ && $project != ultron* ]] || { echo "first-install: TRIAL_PROJECT=$project: want a name of its own, not one that starts with ultron" >&2; exit 2; }

[[ $idle =~ ^[1-9][0-9]*$ ]] || { echo "first-install: TRIAL_IDLE=$idle: want seconds" >&2; exit 2; }
[[ $build_mb =~ ^[1-9][0-9]{2,4}$ ]] && ((build_mb >= 600)) || { echo "first-install: TRIAL_BUILD_MB=$build_mb: want MB, 600 or more" >&2; exit 2; }

say() { printf '\n== %s\n' "$*"; }
bad=0
fault() { printf 'FAULT: %s\n' "$*"; bad=$((bad + 1)); }
die() { printf 'first-install: %s\n' "$*" >&2; exit 1; }

# The commands of the first shell block below a heading, one a line.
block() { awk -v h="## $1" '$0 == h {on = 1; next} on && /^## / {exit} on && /^```/ {if (in_) exit; in_ = 1; next} in_' "$readme"; }

# What this Mac needs beside what the README says: another Ultron runs here.
# Somebody with a free Mac types the line as it is.
here() {
  printf '%s\n' "$1" | sed -e "s|https://github.com/DanielSilva33/ultron.git|\"$T/published.git\" ultron|" -e "s|~/.local/bin/ultron |~/.local/bin/ultron-$project |" \
    -e "s|cmd/ultron init\$|& --project $project --subnet $subnet --port $port --postgres-port $pg_port|"
}

# An engine that does not answer has everything in use.
ask() { docker "$@" || echo "Docker does not answer: $*"; }
# Names in Docker and launchd, and ports, that this run wants and has not.
in_use() {
  local p n
  ask ps -a --format 'container {{.Names}}' | grep -E "^container (${project}-|buildx_buildkit_${builder})|^Docker" || true
  ask ps -a --filter "label=com.docker.compose.project=$project" --format 'container {{.Names}}'
  ask volume ls --format 'volume {{.Name}}' | grep -E "^volume (${project}[-_]|buildx_buildkit_${builder})|^Docker" || true
  ask network ls --format 'network {{.Name}}' | grep -E "^network ${project}_|^Docker" || true
  ask image ls --format 'image {{.Repository}}:{{.Tag}}' | grep -E "^image ${project}-|^Docker" || true
  for n in agent index backup; do
    if launchctl print "gui/$(id -u)/$label.$n" >/dev/null 2>&1; then echo "service $label.$n"; fi
  done
  launchctl print-disabled "gui/$(id -u)" | grep -F "\"$label." || true
  for n in "$login/Library/LaunchAgents/$label."* "$login/Library/Logs/ultron-$project"* "$login/.local/bin/ultron-$project" "$login/.local/share/ultron-$project"; do
    if [[ -e $n ]]; then echo "file $n"; fi
  done
  for p in "$port" "$pg_port"; do
    if nc -z 127.0.0.1 "$p" 2>/dev/null; then echo "port $p"; fi
  done
}
# Every other Ultron here. An index or backup job comes and goes by itself.
others() {
  docker ps -aq | xargs docker inspect --format 'container {{.Name}} {{.Id}} {{.State.Status}} since {{.State.StartedAt}}' | grep -i ultron
  docker volume ls --format 'volume {{.Name}}' | grep -i ultron
  docker network ls --no-trunc --format 'network {{.Name}} {{.ID}}' | grep -i ultron
  docker image ls --no-trunc --format 'image {{.Repository}}:{{.Tag}} {{.ID}}' | grep -i ultron
  launchctl list | awk '$3 ~ /^dev\.ultron/ {print "service", $3, ($3 ~ /\.agent$/ ? "pid " $1 : "")}'
  launchctl print-disabled "gui/$(id -u)" | grep -F '"dev.ultron'
  true
}
same_others() {
  [[ -n ${before+x} ]] || return 0
  local now
  if ! docker version >/dev/null 2>&1; then
    fault "Docker does not answer: what the other Ultrons on this Mac do now is not known"
    unset before
    return 0
  fi
  now=$(others 2>/dev/null | { grep -vF -- "$label" || true; } | sort)
  if [[ $now == "$before" ]]; then
    echo "every other Ultron on this Mac: as before, $(grep -c . <<<"$now" || true) containers, volumes, networks, images and services"
  else
    fault "another Ultron on this Mac changed meanwhile (< before, > now):
$(diff <(printf '%s\n' "$before") <(printf '%s\n' "$now") || true)"
  fi
  unset before
}
# What clears the names of a run that could not do it itself.
ways() {
  cat <<END
  launchctl bootout gui/$(id -u)/$label.agent
  docker rm -f $project-brain $project-migrate $project-pg buildx_buildkit_${builder}0
  docker volume rm $project-pgdata buildx_buildkit_${builder}0_state
  docker network rm ${project}_default ${project}_embed
  docker image ls --format '{{.Repository}}:{{.Tag}}' $project-brain | xargs docker image rm
END
}
# A run that was killed cleans nothing. Another one may be at work.
killed() {
  local d p
  for d in "${TMPDIR:-/tmp}/ultron first install."*; do
    [[ -d $d ]] || continue
    p=$(cat "$d/pid" 2>/dev/null || true)
    if [[ -n $p ]] && ps -o command= -p "$p" | grep -q 'first-install'; then
      echo "another run of this script goes on in $d"
    else
      echo "a run that was killed left $d: its tokens and up to 850 MB of Go's caches. This deletes it:"
      echo "  chmod -R u+w '$d'; rm -rf '$d'"
    fi
  done
}
subnet_in_use() {
  docker network ls -q | xargs docker network inspect --format '{{.Name}} {{range .IPAM.Config}}{{.Subnet}} {{end}}' | grep -F " $subnet " || true
}

for c in git go docker expect jq curl; do command -v "$c" >/dev/null || die "$c is not here"; done
docker version --format '{{.Server.Version}}' >/dev/null || die "Docker does not answer"
engine=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
plugins=$(docker info --format '{{range .ClientInfo.Plugins}}{{println .Path}}{{end}}' | grep -E 'docker-(compose|buildx)$') || die "Docker has no compose and no buildx here"
images=$(docker image ls --format '{{.Repository}}:{{.Tag}}' | sort)
buildkit=moby/buildkit:buildx-stable-1

T="<temp folder>"
[[ $(here "$(block Install | grep "^git clone ")") == *"$T/published.git"* ]] || die "the clone line of $readme does not name the address that this script puts its own copy in the place of"
used=$({ in_use; subnet_in_use; } | sort -u)
earlier=$(killed)
if [[ $earlier == *'that was killed'* && -n $used ]]; then
  earlier="$earlier
and this, before it, what that run started:
$(ways)"
fi
if [[ $mode == plan ]]; then
  echo "clone     HEAD of $repo ($(git rev-parse --short HEAD)), as a published main"
  echo "home      an empty folder with a .claude, as Claude Code leaves it"
  echo "names     project $project: $project-{pg,migrate,brain}, volume $project-pgdata, networks ${project}_*, service $label.agent"
  echo "ports     $port and $pg_port, subnet $subnet"
  echo "builder   $builder: 4 CPUs and $((build_mb - 200)) MB, with a cache of its own that goes with it"
  echo "memory    $build_mb MB free in Docker's machine, or it stops before the build"
  echo "commands  from $readme:"
  { block Install; block 'Take it off'; } | while IFS= read -r l; do printf '  %s\n' "$l"; here "$l" | sed 's/^/    here: /'; done
  [[ -z $earlier ]] || printf '%s\n' "$earlier"
  [[ -z $used ]] || { printf 'in use:\n%s\n' "$used"; exit 1; }
  echo "nothing of that is in use"
  exit 0
fi
[[ -z $used ]] || die "nothing was made, this is in use already:
$used${earlier:+
$earlier}"
[[ -z $earlier ]] || printf '%s\n' "$earlier"

before=$(others 2>/dev/null | sort)
T=$(mktemp -d "${TMPDIR:-/tmp}/ultron first install.XXXXXX")
T=$(cd "$T" && pwd -P)
H="$T/a home"
child='' listener='' installed=0 built=0

# Whatever way this ends. Before the install nothing had these names (in_use),
# so what has them now is this run's.
clean() {
  local s=$? c mine=$((installed + built))
  set +e # Docker may be what died: every step has its turn
  trap '' INT TERM
  trap - EXIT
  [[ -z $listener ]] || kill "$listener" 2>/dev/null || true
  if [[ -n $child ]] && kill -0 "$child" 2>/dev/null; then kill -TERM "$child"; wait "$child" || true; fi
  if [[ $installed == 1 ]]; then
    say "it did not come to its uninstall: cleaning up"
    if launchctl print "gui/$(id -u)/$label.agent" 2>/dev/null | grep -qF "path = $T/"; then launchctl bootout "gui/$(id -u)/$label.agent" || true; fi
    for c in brain migrate pg; do
      case $(docker inspect --format '{{index .Config.Labels "com.docker.compose.project.config_files"}}' "$project-$c" 2>/dev/null || true) in
        "$T"/*) docker rm -f "$project-$c" || true ;;
      esac
    done
    # Not there is fine: how far it came is not known. in_use has the last word.
    for c in "${project}_default" "${project}_embed"; do docker network rm "$c" 2>/dev/null || true; done
    docker volume rm "$project-pgdata" 2>/dev/null || true
    docker image ls --format '{{.Repository}}:{{.Tag}}' "$project-brain" | while IFS= read -r c; do docker image rm "$c" || true; done
  fi
  drop_builder
  chmod -R u+w "$T" 2>/dev/null || true # Go keeps its modules read-only
  rm -rf "$T"
  if ((mine)); then
    c=$(in_use | sort -u)
    [[ -z $c ]] || { fault "left behind: $c"; printf 'when Docker answers, this clears all of it:\n%s\n' "$(ways)"; }
  fi
  same_others
  [[ $s != 0 || $bad == 0 ]] || s=1
  exit "$s"
}
drop_builder() {
  [[ $built == 1 ]] || return 0
  HOME="$H" DOCKER_HOST="$engine" docker buildx rm "$builder" >/dev/null 2>&1 || true
  grep -qxF "$buildkit" <<<"$images" || docker image rm "$buildkit" >/dev/null 2>&1 || true
  built=0
}
trap clean EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

echo $$ >"$T/pid"
mkdir -p "$T/tmp" "$T/out"
# Docker Desktop makes these links in every home it starts in.
new_home() {
  H=$1 extra=() dir=$T
  mkdir -p "$H/.docker/cli-plugins"
  while IFS= read -r p; do ln -s "$p" "$H/.docker/cli-plugins/"; done <<<"$plugins"
  as_new=(env -i "HOME=$H" "PATH=$(dirname "$(command -v go)"):$(dirname "$(command -v docker)"):/usr/bin:/bin:/usr/sbin:/sbin"
    "TMPDIR=$T/tmp" "USER=$USER" TERM=xterm SHELL=/bin/bash LANG=en_US.UTF-8 "DOCKER_HOST=$engine" GOMAXPROCS=4 GOFLAGS=-p=4)
}
new_home "$H"

# A person at a terminal: Return on a question that proposes an answer, y on
# one that asks for it.
cat >"$T/person.exp" <<'EOF'
set timeout -1
trap { send "\003" } {SIGINT SIGTERM}
spawn -noecho {*}$argv
expect {
  -re {\[y/N\] $} { send "y\r"; exp_continue }
  -re {\]: $} { send "\r"; exp_continue }
  eof
}
exit [lindex [wait] 3]
EOF
n=0
# type_ LINE runs it in $dir and keeps the folder it ends in; its words go to $out.
type_() {
  n=$((n + 1)) out="$T/out/$n.txt" status=0
  local began=$SECONDS
  printf '\n$ %s\n' "$1"
  "${as_new[@]}" env ${extra[@]+"${extra[@]}"} nice -n 10 /usr/bin/expect "$T/person.exp" /bin/bash -c 'cd "$1" || exit; eval "$2"; s=$?; pwd >"$3"; exit $s' - "$dir" "$1" "$T/cwd" >"$out.raw" 2>&1 </dev/null &
  child=$!
  wait "$child" || status=$?
  child=''
  tr -d '\r' <"$out.raw" >"$out"
  cat "$out"
  took=$((SECONDS - began))
  echo "[exit $status, $took s]"
  dir=$(cat "$T/cwd" 2>/dev/null || echo "$dir")
}

# An install names its service and containers after the project in config.json.
own_home() {
  jq -e --arg n "$project" --argjson p "$port" --argjson g "$pg_port" '.brain | .project == $n and .port == $p and .postgres_port == $g' "$H/.config/ultron/config.json" >/dev/null 2>&1
}

if [[ $mode == cases ]]; then
  say "one build of the command, then a new home for each case"
  GOTOOLCHAIN=auto go build -o "$T/ultron" ./cmd/ultron
  flags="--project $project --subnet $subnet --port $port --postgres-port $pg_port"
  U="\"$T/ultron\""
  want() { [[ $status == "$1" ]] || fault "exit $status, want $1"; grep -qF -- "$2" "$out" || fault "it does not say: $2"; }
  hold() { nc -lk 127.0.0.1 "$port" >/dev/null 2>&1 & listener=$!; sleep 1; }
  let_go() { kill "$listener"; wait "$listener" 2>/dev/null || true; listener=''; }

  say "no Claude Code folder"
  new_home "$T/claude home"
  type_ "$U init $flags"; want 0 "Claude Code is not on this Mac"
  type_ "$U install --plan --from \"$repo\""; want 0 "Start Claude Code once, then run install again"
  type_ "$U doctor"; want 1 "RED"

  say "Docker is not running"
  new_home "$T/stopped home"
  extra=("DOCKER_HOST=unix://$T/no.sock")
  type_ "$U init $flags"; want 1 "Docker is not running"
  extra=()
  type_ "$U init $flags"; want 0 "next:"
  own_home || fault "the config.json of this init does not pass the check before an install"
  extra=("DOCKER_HOST=unix://$T/no.sock")
  type_ "$U brain up --from \"$repo\""; want 1 "Docker is not running"

  say "Docker is not installed"
  new_home "$T/without home"
  extra=("PATH=/usr/bin:/bin:/usr/sbin:/sbin")
  type_ "$U init $flags"; want 1 "Docker is not installed"

  say "another program has the port"
  new_home "$T/port home"
  hold
  type_ "$U init $flags"; want 1 "port $port is taken by another program"
  let_go
  type_ "$U init $flags"; want 0 "next:"
  hold
  type_ "$U brain up --from \"$repo\""; want 1 "port $port is taken by another program"
  let_go

  left=$(in_use | sort -u)
  [[ -z $left ]] || fault "left behind: $left"
  same_others
  say "$bad faults"
  [[ $bad == 0 ]]
  exit
fi

say "a published repository with this commit as main, an empty home"
git init -q --bare "$T/published.git"
git -C "$T/published.git" fetch -q "$repo" HEAD:refs/heads/main
git -C "$T/published.git" symbolic-ref HEAD refs/heads/main
mkdir "$H/.claude" # Claude Code ran once
built=1
"${as_new[@]}" docker buildx create --name "$builder" --driver docker-container --driver-opt default-load=true \
  --driver-opt memory="$((build_mb - 200))m" --driver-opt cpu-period=100000 --driver-opt cpu-quota=400000 >/dev/null
as_new+=("BUILDX_BUILDER=$builder")
"${as_new[@]}" docker buildx inspect --bootstrap "$builder" >/dev/null
free=$(docker exec "buildx_buildkit_${builder}0" cat /proc/meminfo | awk '$1 == "MemAvailable:" {print int($2 * 1.024 / 1000)}') # the machine's, not the container's
[[ -n $free ]] || die "Docker's machine does not say how much memory it has free"
((free >= build_mb)) || die "Docker's machine has $free MB of memory free, and a build beside what runs there wants $build_mb: stop a container, or give Docker more memory in its settings"
echo "Docker's machine has $free MB of memory free"

say "the README's commands"
lines=()
while IFS= read -r l; do lines+=("$l"); done < <(block Install)
((${#lines[@]} == 6)) || die "the README's Install block has ${#lines[@]} commands, want 6"
for i in 0 1 2 3 4 5; do
  l=${lines[$i]}
  if ((i > 2)) || [[ $l == *install* ]]; then
    own_home || die "nothing was installed: the home here is not the trial's own. Its config.json does not name project $project with ports $port and $pg_port, and an install from it could take the place of the Ultron that runs on this Mac. This script gives those names to a line that ends in \`cmd/ultron init\`; the README has \`${lines[2]}\`"
    installed=1
  fi
  type_ "$(here "$l")"
  for _ in 1 2 3 4; do # a Mac at work: the person waits and tries again
    [[ $status != 0 ]] && grep -q 'too slow' "$out" || break
    fault "\`$l\` refuses: $(grep -o 'too slow.*' "$out")"
    sleep 30
    type_ "$(here "$l")"
  done
  [[ $status == 0 ]] || die "a stranger stops here: \`$l\` ends with $status"
  [[ $l != export\ * ]] || extra+=("${l#export }") # the same terminal
  if ((i > 1 && i < 5)); then
    after=${lines[$((i + 1))]}
    grep 'next:' "$out" | grep -qF -- "${after#*ultron }" || fault "its text does not name the next command, $after"
  fi
  [[ $l != *'brain up' ]] || echo "the first build and start took $took s"
done
grep -q "http://127.0.0.1:$port" "$out" || fault "doctor does not name the board's address"

say "a session: Claude Code's events go to the command in settings.json"
demo="$H/code/demo-app"
mkdir -p "$demo"
"${as_new[@]}" git init -q "$demo"
session=0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90
for e in SessionStart Stop SessionEnd; do
  hook=$(jq -r --arg e "$e" '.hooks[$e][0].hooks[0].command // empty' "$H/.claude/settings.json")
  [[ -n $hook ]] || { fault "settings.json has no entry for $e"; continue; }
  jq -nc --arg e "$e" --arg d "$demo" --arg s "$session" --arg t "$H/.claude/projects/demo/$session.jsonl" \
    '{hook_event_name: $e, session_id: $s, cwd: $d, transcript_path: $t, permission_mode: "default", source: "startup", model: "claude-opus-5", prompt: "hello", reason: "other"}' |
    "${as_new[@]}" /bin/bash -c "cd \"\$1\" && $hook" - "$demo" || fault "the hook fails on $e"
done
seen=''
for _ in $(seq 60); do
  seen=$(curl -fsS -m 5 -H "Authorization: Bearer $(cat "$H/.config/ultron/tokens/agent")" -H 'X-Ultron-Client: first-install' "http://127.0.0.1:$port/v1/runs" | grep -oF "$session" | head -1 || true)
  [[ -z $seen ]] || break
  sleep 1
done
if [[ -n $seen ]]; then echo "the board's API has the session"; else fault "the board's API does not have the session after a minute"; fi

say "a task, and a search by words"
clone=$dir dir=$demo
type_ "$(here '~/.local/bin/ultron doctor')"; [[ $status == 0 ]] || fault "doctor is not green after the first session"
type_ "$(here '~/.local/bin/ultron item add "Write the changelog"')"; [[ $status == 0 ]] || fault "item add ends with $status"
type_ "$(here '~/.local/bin/ultron search "changelog"')"
[[ $status == 0 ]] && grep -q 'Write the changelog' "$out" || fault "the search does not find the task"
dir=$clone

if ((measure)); then
  say "$idle idle seconds, then the CPU of $((idle / 2 + 1)) more"
  agent=$(launchctl print "gui/$(id -u)/$label.agent" | awk '$1 == "pid" {print $3; exit}')
  stats() { curl -fsS --unix-socket "${engine#unix://}" "http://localhost/containers/$1/stats?stream=false"; }
  cpu() { stats "$1" | jq .cpu_stats.cpu_usage.total_usage; }
  sleep "$idle" & child=$!; wait "$child"
  p0=$(cpu "$project-pg") b0=$(cpu "$project-brain") a0=$(ps -o cputime= -p "$agent") t0=$SECONDS
  sleep "$((idle / 2 + 1))" & child=$!; wait "$child"; child=''
  p1=$(cpu "$project-pg") b1=$(cpu "$project-brain") a1=$(ps -o cputime= -p "$agent") t1=$SECONDS
  for c in pg brain; do
    stats "$project-$c" | jq -r --arg c "$c" '"\($c) memory: \((.memory_stats.usage - (.memory_stats.stats.inactive_file // 0)) / 1048576 | floor) MB of \(.memory_stats.limit / 1048576 | floor)"'
  done
  awk -v p=$((p1 - p0)) -v b=$((b1 - b0)) -v t=$((t1 - t0)) 'BEGIN {printf "pg CPU: %.2f%% of a core\nbrain CPU: %.2f%% of a core\n", p / t / 1e7, b / t / 1e7}'
  echo "agent memory: $(($(ps -o rss= -p "$agent") / 1024)) MB, CPU time $a0 -> $a1 in $((t1 - t0)) s"
  docker image ls --format '{{.Repository}}:{{.Tag}} {{.Size}}' | grep -E "^($project-brain|pgvector/pgvector):" | sort -u
  echo "volume: $(docker exec "$project-pg" du -sm /var/lib/postgresql/data | cut -f1) MB"
  echo "program: $(du -sm "$H/.local/share/ultron-$project" | cut -f1) MB"
  echo "Go's own caches: modules and toolchain $(du -sm "$H/go" | cut -f1) MB, build $(du -sm "$H/Library/Caches/go-build" | cut -f1) MB"
  echo "Docker's build cache: $("${as_new[@]}" docker buildx du --builder "$builder" | awk '/^Total/ {print $2}')"
fi

say "the uninstall, in a new terminal"
extra=()
type_ "$(here "$(block 'Take it off')")"
[[ $status == 0 ]] || die "the uninstall ends with $status"
all=$(sed -n 's/.*to delete these too: //p' "$out")
[[ -n $all ]] || die "the uninstall does not say how to delete the data"
type_ "$all"
[[ $status == 0 ]] || die "\`$all\` ends with $status"
installed=0

say "what is left"
drop_builder
left=$(in_use | sort -u)
[[ -z $left ]] || fault "left behind: $left"
for p in "$H/.config/ultron" "$H/.local/share/ultron-$project" "$H/.local/bin/ultron-$project"; do
  if [[ -e $p || -L $p ]]; then fault "still there: $p"; fi
done
if [[ $(jq '[.hooks // {} | .[]] | length' "$H/.claude/settings.json" 2>/dev/null || echo 0) != 0 ]]; then fault "settings.json still has hooks"; fi
echo "in the home, beside the clone:"
(cd "$H" && find . -type f -not -path './go/*' -not -path './Library/Caches/*' -not -path './.docker/*' -not -path './code/*' | sort | sed 's/^/  /'; du -sh go Library/Caches/go-build 2>/dev/null | sed 's/^/  /') || true
new=$(comm -13 <(printf '%s\n' "$images") <(docker image ls --format '{{.Repository}}:{{.Tag}}' | sort))
[[ -z $new ]] || printf 'images that were not on this Mac before:\n%s\n' "$new"
same_others
say "$bad faults"
[[ $bad == 0 ]]
