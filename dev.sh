#!/usr/bin/env bash
# UpSeek 本地一键启动：compose 中间件 -> ASR/视觉推理 + Vite -> 后端（默认 Java 控制面 + Go Worker，--backend=go 切回 Go 单体）。
# Ctrl+C 按启动的逆序停止；默认连 compose 中间件一起 stop（--keep-infra 可保留）。
set -Eeuo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
COMPOSE=(docker compose)
PIDS=()
LAST_PID=""
COMPOSE_STARTED=0
KEEP_INFRA=0
SHUTTING_DOWN=0

INFRA=1
INFERENCE=1
FRONTEND=1
RELOAD=1
BACKEND="${UPSEEK_BACKEND:-java}"
AIR_BIN=""

usage() {
  cat <<'EOF'
Usage: ./dev.sh [options]

启动顺序：compose 中间件 -> ASR/视觉推理 + Vite -> 后端（默认 Java 控制面 + Go Worker，可选 Go 单体）。
Ctrl+C 停止所有应用进程；默认随后执行 docker compose stop。

Options:
  --backend=java|go 选择控制面实现（默认 java；也可设 UPSEEK_BACKEND=go）
  --no-infra        中间件已在运行：跳过 compose 的启动与停止
  --no-inference    跳过 ASR/视觉推理（只调 UI 或无 GPU 时）
  --no-frontend     不启动 Vite
  --no-reload       Go 后端改回「构建一次再运行」（默认用 air 热重载；仅 --backend=go）
  --keep-infra      Ctrl+C 时保留 compose 中间件
  -h, --help        显示本帮助
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

service_alive() {
  local pid="$1" state
  kill -0 "$pid" 2>/dev/null || return 1
  state="$(awk '{print $3}' "/proc/$pid/stat" 2>/dev/null || true)"
  [[ "$state" != Z ]]
}

declare -A SEEN_PIDS=()
TREE_PIDS=()

add_tracked_pid() {
  local pid="$1"
  [[ -n "$pid" && "$pid" != "$$" && "$pid" != "$BASHPID" ]] || return 0
  if [[ -z "${SEEN_PIDS[$pid]:-}" ]]; then
    SEEN_PIDS[$pid]=1
    TREE_PIDS+=("$pid")
  fi
}

collect_tree() {
  local pid="$1" child
  [[ -n "$pid" ]] || return 0
  while IFS= read -r child; do
    [[ -n "$child" ]] && collect_tree "$child"
  done < <(pgrep -P "$pid" 2>/dev/null || true)
  add_tracked_pid "$pid"
}

append_air_orphans() {
  local pid
  while IFS= read -r pid; do
    add_tracked_pid "$pid"
  done < <(pgrep -f "$ROOT/golang/tmp/upseek" 2>/dev/null || true)
}

cleanup() {
  trap - EXIT INT TERM
  (( SHUTTING_DOWN )) && return
  if ((${#PIDS[@]} == 0)) && ((COMPOSE_STARTED == 0)); then
    return
  fi
  SHUTTING_DOWN=1

  if ((${#PIDS[@]})); then
    printf '\n==> stopping app processes\n'
    SEEN_PIDS=()
    TREE_PIDS=()
    local i pid tick alive
    # 发信号前先拍下完整后代快照，避免 air 等父进程先退出导致子进程过继给 init 后脱离 pgrep -P。
    for ((i = ${#PIDS[@]} - 1; i >= 0; i--)); do collect_tree "${PIDS[i]}"; done
    append_air_orphans
    for pid in "${TREE_PIDS[@]}"; do
      kill -s TERM "$pid" 2>/dev/null || true
    done

    # 最多等 5s（覆盖 .air.toml 的 kill_delay=3s）；若全部提前退出则立即结束等待。
    for ((tick = 0; tick < 25; tick++)); do
      for ((i = ${#PIDS[@]} - 1; i >= 0; i--)); do collect_tree "${PIDS[i]}"; done
      append_air_orphans
      alive=0
      for pid in "${TREE_PIDS[@]}"; do
        if service_alive "$pid"; then
          kill -s TERM "$pid" 2>/dev/null || true
          alive=1
        fi
      done
      (( alive )) || break
      sleep 0.2
    done

    for pid in "${TREE_PIDS[@]}"; do
      if service_alive "$pid"; then
        kill -s KILL "$pid" 2>/dev/null || true
      fi
    done
    for ((i = ${#PIDS[@]} - 1; i >= 0; i--)); do wait "${PIDS[i]}" 2>/dev/null || true; done
    rm -rf "$ROOT/golang/tmp"
  fi

  if ((COMPOSE_STARTED && !KEEP_INFRA)); then
    printf '==> stopping middleware\n'
    "${COMPOSE[@]}" stop >/dev/null 2>&1 || true
  fi
  printf '==> stopped\n'
}

on_signal() {
  printf '\n==> interrupted\n'
  exit 130
}

trap on_signal INT TERM
trap cleanup EXIT

port_in_use() {
  (exec 3<>"/dev/tcp/127.0.0.1/$1") >/dev/null 2>&1
}

check_port_free() {
  local port="$1" what="$2"
  if port_in_use "$port"; then
    die "port $port 已被占用（$what）；先停掉已有实例，或用 --no-* 跳过对应服务"
  fi
}

wait_port() {
  local port="$1" name="$2" timeout="${3:-180}" start=$SECONDS announced=0
  while ! port_in_use "$port"; do
    if ((!announced)); then
      printf '  waiting for %-12s :%s ...\n' "$name" "$port"
      announced=1
    fi
    if ((SECONDS - start >= timeout)); then
      printf '  timeout:    %-12s :%s\n' "$name" "$port"
      return 1
    fi
    sleep 0.2
  done
  printf '  ready:      %-12s :%s\n' "$name" "$port"
}

wait_healthy() {
  local svc="$1" timeout="${2:-180}" start=$SECONDS announced=0 cid health
  while :; do
    cid="$( "${COMPOSE[@]}" ps -q "$svc" 2>/dev/null || true )"
    if [[ -n "$cid" ]]; then
      health="$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$cid" 2>/dev/null || true)"
      case "$health" in
        healthy|none) printf '  ready:      %-12s healthy\n' "$svc"; return 0 ;;
        unhealthy) printf '  unhealthy:  %-12s\n' "$svc"; "${COMPOSE[@]}" logs --tail=80 "$svc" || true; return 1 ;;
      esac
    fi
    if ((!announced)); then
      printf '  waiting for %-12s healthy ...\n' "$svc"
      announced=1
    fi
    if ((SECONDS - start >= timeout)); then
      printf '  timeout:    %-12s healthy\n' "$svc"
      "${COMPOSE[@]}" logs --tail=80 "$svc" || true
      return 1
    fi
    sleep 0.2
  done
}

wait_init() {
  local svc="$1" timeout="${2:-180}" start=$SECONDS announced=0 cid state
  while :; do
    cid="$( "${COMPOSE[@]}" ps -a -q "$svc" 2>/dev/null || true )"
    if [[ -n "$cid" ]]; then
      state="$(docker inspect -f '{{.State.Status}} {{.State.ExitCode}}' "$cid" 2>/dev/null || true)"
      case "$state" in
        "exited 0") printf '  ready:      %-12s init\n' "$svc"; return 0 ;;
        exited*) printf '  failed:     %-12s init (%s)\n' "$svc" "$state"; "${COMPOSE[@]}" logs --tail=80 "$svc" || true; return 1 ;;
      esac
    fi
    if ((!announced)); then
      printf '  waiting for %-12s init ...\n' "$svc"
      announced=1
    fi
    if ((SECONDS - start >= timeout)); then
      printf '  timeout:    %-12s init\n' "$svc"
      "${COMPOSE[@]}" logs --tail=80 "$svc" || true
      return 1
    fi
    sleep 0.2
  done
}

init_up_to_date() {
  local svc="$1" backing_svc="$2" cid state fin fin_ts backing_cid backing_created backing_ts f mtime
  shift 2
  cid="$( "${COMPOSE[@]}" ps -a -q "$svc" 2>/dev/null || true )"
  [[ -n "$cid" ]] || return 1
  state="$(docker inspect -f '{{.State.Status}} {{.State.ExitCode}}' "$cid" 2>/dev/null || true)"
  [[ "$state" == "exited 0" ]] || return 1
  fin="$(docker inspect -f '{{.State.FinishedAt}}' "$cid" 2>/dev/null || true)"
  fin_ts="$(date -d "$fin" +%s 2>/dev/null || echo 0)"
  (( fin_ts > 0 )) || return 1
  if [[ -n "$backing_svc" ]]; then
    backing_cid="$( "${COMPOSE[@]}" ps -a -q "$backing_svc" 2>/dev/null || true )"
    [[ -n "$backing_cid" ]] || return 1
    backing_created="$(docker inspect -f '{{.Created}}' "$backing_cid" 2>/dev/null || true)"
    backing_ts="$(date -d "$backing_created" +%s 2>/dev/null || echo 0)"
    (( backing_ts > 0 && backing_ts <= fin_ts )) || return 1
  fi
  for f in "$@"; do
    mtime="$(stat -c '%Y' "$f" 2>/dev/null || echo 0)"
    (( mtime <= fin_ts )) || return 1
  done
  return 0
}

ensure_init() {
  local svc="$1" backing_svc="$2" timeout="${3:-180}" cid status
  shift 3
  if init_up_to_date "$svc" "$backing_svc" "$@"; then
    printf '  ready:      %-12s init (up-to-date)\n' "$svc"
    return 0
  fi
  cid="$( "${COMPOSE[@]}" ps -a -q "$svc" 2>/dev/null || true )"
  status=""
  if [[ -n "$cid" ]]; then
    status="$(docker inspect -f '{{.State.Status}}' "$cid" 2>/dev/null || true)"
  fi
  if [[ "$status" != "running" ]]; then
    "${COMPOSE[@]}" up -d --no-deps --force-recreate "$svc" >/dev/null 2>&1 || return 1
  fi
  if wait_init "$svc" "$timeout"; then return 0; fi
  printf '  %-12s init failed; retrying once\n' "$svc"
  "${COMPOSE[@]}" up -d --no-deps --force-recreate "$svc" >/dev/null 2>&1 || return 1
  wait_init "$svc" "$timeout"
}

start_service() {
  local name="$1" dir="$2"
  shift 2
  ( cd "$dir" && exec "$@" ) \
    > >(sed -u "s/^/[$name] /" >&2) 2>&1 &
  LAST_PID=$!
  PIDS+=("$LAST_PID")
  printf '  %-9s pid %s\n' "$name" "$LAST_PID"
}

ensure_node() {
  local dir
  if ! command -v node >/dev/null; then
    for dir in "$HOME/.local/share/fnm/aliases/default/bin" "$HOME"/.nvm/versions/node/*/bin; do
      if [[ -x "$dir/node" ]]; then
        PATH="$dir:$PATH"
        export PATH
        break
      fi
    done
  fi
  if ! command -v pnpm >/dev/null; then
    for dir in "$HOME/.local/share/pnpm" "$HOME/.local/share/fnm/aliases/default/bin" "$HOME"/.nvm/versions/node/*/bin; do
      if [[ -x "$dir/pnpm" ]]; then
        PATH="$dir:$PATH"
        export PATH
        break
      fi
    done
  fi
  command -v node >/dev/null && command -v pnpm >/dev/null
}

wait_http() {
  local name="$1" url="$2" pid="$3" timeout="$4" start=$SECONDS announced=0
  while :; do
    if curl -fsS --max-time 1 "$url" >/dev/null 2>&1; then
      printf '  ready:      %-12s %s\n' "$name" "$url"
      return 0
    fi
    if ! service_alive "$pid"; then
      printf '  exited:     %-12s %s\n' "$name" "$url"
      return 1
    fi
    if [[ "$name" == "backend" && -s "$ROOT/golang/build-errors.log" ]]; then
      printf '  build failed: %s\n' "$name"
      return 1
    fi
    if ((!announced)); then
      printf '  waiting for %-12s %s ...\n' "$name" "$url"
      announced=1
    fi
    if ((SECONDS - start >= timeout)); then
      printf '  timeout:    %-12s %s\n' "$name" "$url"
      return 1
    fi
    sleep 0.2
  done
}

while (($#)); do
  case "$1" in
    --backend=*) BACKEND="${1#--backend=}" ;;
    --backend)
      shift
      (($#)) || die "--backend 需要参数：go 或 java"
      BACKEND="$1"
      ;;
    --no-infra) INFRA=0 ;;
    --no-inference) INFERENCE=0 ;;
    --no-frontend) FRONTEND=0 ;;
    --reload) RELOAD=1 ;;
    --no-reload) RELOAD=0 ;;
    --keep-infra) KEEP_INFRA=1 ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "unknown option: $1" ;;
  esac
  shift
done

case "$BACKEND" in
  go|java) ;;
  *) die "未知 --backend=$BACKEND（仅支持 go 或 java）" ;;
esac

if ((!INFRA && KEEP_INFRA)); then
  die "--keep-infra 只在启动 compose 时有意义"
fi

command -v curl >/dev/null || die "缺少 curl"
command -v pgrep >/dev/null || die "缺少 pgrep（procps）"
command -v go >/dev/null || die "缺少 go"
if [[ "$BACKEND" == "java" ]]; then
  command -v java >/dev/null || die "缺少 java（需 JDK 21+）"
elif ((RELOAD)); then
  if command -v air >/dev/null; then
    AIR_BIN="$(command -v air)"
  elif [[ -x "$HOME/go/bin/air" ]]; then
    AIR_BIN="$HOME/go/bin/air"
  else
    # 热重载是默认路径，但装不上 air 不该让整个启动失败。
    printf 'warning: 未找到 air，后端改为构建一次再运行；安装：go install github.com/air-verse/air@latest\n' >&2
    RELOAD=0
  fi
fi
if ((INFERENCE)); then
  command -v uv >/dev/null || die "缺少 uv"
fi
if ((INFRA)); then
  command -v docker >/dev/null || die "缺少 docker"
  "${COMPOSE[@]}" version >/dev/null 2>&1 || die "docker compose 不可用"
fi
if ((FRONTEND)); then
  ensure_node || die "缺少 node/pnpm（已尝试 PATH、pnpm 默认目录、fnm 默认版本、nvm 版本目录）"
fi

check_port_free 8090 backend
[[ "$BACKEND" == "java" ]] && check_port_free 8103 worker-rpc
((INFERENCE)) && check_port_free 8101 ASR
((INFERENCE)) && check_port_free 8102 visual
((FRONTEND)) && check_port_free 5173 frontend

# 第一阶段：先启动 Docker 中间件（此时无后台应用日志抢终端，Compose 原生交互动画保持干净）；
# 仅在未初始化或配置变更时附带 s3-init / rocketmq-init，热启动跳过重复跑 mqadmin。
if ((INFRA)); then
  printf '==> starting middleware\n'
  COMPOSE_STARTED=1
  UP_SVCS=(
    mysql redis-core redis-cache qdrant
    seaweedfs seaweedfs-admin seaweedfs-worker
    rmqnamesrv rmqbroker rmqproxy
  )
  if [[ "$BACKEND" == "java" ]]; then
    UP_SVCS+=(elasticsearch)
  fi
  if ! init_up_to_date s3-init seaweedfs "$ROOT/deploy/seaweedfs/lifecycle.json" "$ROOT/deploy/seaweedfs/cors.json"; then
    UP_SVCS+=(s3-init)
  fi
  if ! init_up_to_date rocketmq-init rmqbroker \
    "$ROOT/deploy/rocketmq/init.sh" \
    "$ROOT/deploy/rocketmq/topics.json" \
    "$ROOT/deploy/rocketmq/groups.json"; then
    UP_SVCS+=(rocketmq-init)
  fi
  "${COMPOSE[@]}" up -d "${UP_SVCS[@]}"
  wait_port 3307 mysql || die "mysql 未就绪"
  wait_port 6380 redis-core || die "redis-core 未就绪"
  wait_port 6381 redis-cache || die "redis-cache 未就绪"
  wait_port 6333 qdrant || die "qdrant 未就绪"
  if [[ "$BACKEND" == "java" ]]; then
    wait_healthy elasticsearch || die "elasticsearch 未就绪"
    wait_port 9200 elasticsearch || die "elasticsearch 端口未就绪"
  fi
  wait_healthy seaweedfs || die "seaweedfs 未就绪"
  wait_port 8333 seaweedfs || die "seaweedfs 端口未就绪"
  ensure_init s3-init seaweedfs 180 "$ROOT/deploy/seaweedfs/lifecycle.json" "$ROOT/deploy/seaweedfs/cors.json" || die "s3-init 失败"
  wait_healthy rmqbroker || die "rmqbroker 路由注册未就绪"
  wait_healthy rmqproxy || die "rmqproxy 未就绪"
  wait_port 8081 rocketmq || die "rocketmq 未就绪"
  ensure_init rocketmq-init rmqbroker 180 \
    "$ROOT/deploy/rocketmq/init.sh" \
    "$ROOT/deploy/rocketmq/topics.json" \
    "$ROOT/deploy/rocketmq/groups.json" || die "rocketmq-init 失败"
fi

# 第二阶段：并发拉起无相互依赖的 ASR / 视觉推理与 Vite 前端（实时日志直出）。
if ((INFERENCE)); then
  if [[ ! -x "$ROOT/python/.venv/bin/python" ]]; then
    printf '==> syncing python environment\n'
    ( cd "$ROOT/python" && uv sync )
  fi
  ( cd "$ROOT/python" && uv run --no-sync python -m upseek_inference.models ) || die "推理模型未就绪"
fi

if ((FRONTEND)) && [[ ! -d "$ROOT/frontend/node_modules" ]]; then
  printf '==> installing frontend dependencies\n'
  ( cd "$ROOT/frontend" && pnpm install --frozen-lockfile )
fi

if ((INFERENCE)); then
  printf '==> starting inference\n'
  start_service asr "$ROOT/python" uv run --no-sync python -m upseek_inference.serve asr --port 8101
  asr_pid=$LAST_PID
  start_service visual "$ROOT/python" uv run --no-sync python -m upseek_inference.serve visual --port 8102
  visual_pid=$LAST_PID
fi

if ((FRONTEND)); then
  printf '==> starting frontend\n'
  start_service frontend "$ROOT/frontend" pnpm run dev --host 127.0.0.1
  frontend_pid=$LAST_PID
fi

if ((INFERENCE)); then
  wait_http asr http://127.0.0.1:8101/readyz "$asr_pid" 600 || die "ASR 未就绪"
  wait_http visual http://127.0.0.1:8102/readyz "$visual_pid" 600 || die "视觉服务未就绪"
fi
if ((FRONTEND)); then
  wait_http frontend http://127.0.0.1:5173/ "$frontend_pid" 120 || die "前端未就绪"
fi

# 第三阶段：启动后端。
rm -f "$ROOT/golang/build-errors.log"
if [[ "$BACKEND" == "java" ]]; then
  printf '==> building go worker\n'
  ( cd "$ROOT/golang" && go build -o upseek ./cmd/upseek )
  printf '==> starting go worker (UPSEEK_ROLE=worker, extractor rpc :8103)\n'
  start_service worker "$ROOT/golang" env UPSEEK_ROLE=worker UPSEEK_EXTRACTOR_ADDR=127.0.0.1:8103 ./upseek
  worker_pid=$LAST_PID
  wait_http worker http://127.0.0.1:8103/healthz "$worker_pid" 60 || die "Go Worker 未就绪"

  java_jar="$ROOT/java/target/upseek-control-plane-0.1.0-SNAPSHOT.jar"
  java_stamp="$ROOT/java/target/.dev-built"
  if [[ ! -f "$java_jar" || ! -f "$java_stamp" ]] || [[ -n "$(find "$ROOT/java/src" "$ROOT/java/pom.xml" -newer "$java_stamp" -print -quit 2>/dev/null)" ]]; then
    command -v mvn >/dev/null || die "缺少 mvn（无法构建 Java 控制面 Fat JAR）"
    printf '==> building java control plane\n'
    # shellcheck disable=SC2086
    ( cd "$ROOT/java" && mvn -B -DskipTests ${UPSEEK_MVN_ARGS:-} package )
    touch "$java_stamp"
  fi
  printf '==> starting java control plane\n'
  start_service backend "$ROOT/java" java -jar "$java_jar"
  backend_pid=$LAST_PID
  wait_http backend http://127.0.0.1:8090/readyz "$backend_pid" 120 || die "Java 控制面未就绪"
else
  if ((RELOAD)); then
    printf '==> starting backend (air, live reload)\n'
    start_service backend "$ROOT/golang" "$AIR_BIN" -c .air.toml
  else
    printf '==> building backend\n'
    ( cd "$ROOT/golang" && go build -o upseek ./cmd/upseek )
    start_service backend "$ROOT/golang" ./upseek
  fi
  backend_pid=$LAST_PID
  wait_http backend http://127.0.0.1:8090/readyz "$backend_pid" 120 || die "后端未就绪"
fi

printf '\n==> all services ready\n'
if ((FRONTEND)); then
  printf '    frontend  http://127.0.0.1:5173\n'
fi
printf '    backend   http://127.0.0.1:8090 (%s)\n' "$BACKEND"
if [[ "$BACKEND" == "java" ]]; then
  printf '    worker    http://127.0.0.1:8103\n'
fi
if ((INFERENCE)); then
  printf '    asr       http://127.0.0.1:8101\n'
  printf '    visual    http://127.0.0.1:8102\n'
fi
printf '    Ctrl+C stops all services\n'

wait -n "${PIDS[@]}" || true
printf '\n==> a service exited; shutting down the rest\n'
exit 1
