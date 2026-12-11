#!/usr/bin/env bash
# 开发环境后端：监视 Go 源码变化，自动重新构建并重启服务。
# 用法：scripts/dev-backend.sh [透传给 niuma 的参数]，默认监听 :28487（可用 NIUMA_ADDR 覆盖），其余等价 `go run ./cmd/niuma server`。
# 先构建、构建成功才重启旧进程；构建失败时旧服务继续运行，等下一次保存再重试。
set -u
cd "$(dirname "$0")/.."

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  . ./.env
  set +a
fi

# 开发前端（Vite，28488）把 /api 代理到这里；18487/18488 留给可能部署在同一台机器上的生产环境。
export NIUMA_ADDR="${NIUMA_ADDR:-:28487}"

if [ -z "${NIUMA_DATABASE_URL:-}" ]; then
  if (exec 3<>/dev/tcp/127.0.0.1/15487) 2>/dev/null; then
    exec 3>&- 2>/dev/null || true
    export NIUMA_DATABASE_URL="postgres://niuma:${PG_PASSWORD:-niuma_dev_pass}@127.0.0.1:15487/niuma?sslmode=disable"
    echo "==> detected local PostgreSQL on 127.0.0.1:15487; using persistent store"
  fi
fi

GO=/usr/local/go/bin/go
BIN=bin/niuma-dev
MARK=bin/.dev-backend.stamp
mkdir -p bin
touch "$MARK"

child=0
cleanup() {
  if [ "$child" -ne 0 ]; then
    kill "$child" 2>/dev/null
    wait "$child" 2>/dev/null
  fi
}
trap cleanup EXIT

start() {
  "$BIN" server "$@" &
  child=$!
  echo "==> backend running (pid $child)"
}

build_and_restart() {
  echo "==> building backend..."
  if ! "$GO" build -o "$BIN" ./cmd/niuma; then
    echo "==> build failed; keeping old process, waiting for next change" >&2
    return
  fi
  if [ "$child" -ne 0 ]; then
    kill "$child" 2>/dev/null
    wait "$child" 2>/dev/null
    child=0
  fi
  start
}

build_and_restart
while true; do
  sleep 0.5
  if [ "$child" -ne 0 ] && ! kill -0 "$child" 2>/dev/null; then
    wait "$child"
    code=$?
    child=0
    echo "==> backend exited (code $code)"
  fi
  changed=$(find cmd internal web go.mod go.sum \
    \( -name '*.go' -o -name 'go.mod' -o -name 'go.sum' \) -newer "$MARK" -print -quit 2>/dev/null)
  [ -z "$changed" ] && continue
  touch "$MARK" # 先推进标记：构建失败也不能让同一处变化反复触发重建
  echo "==> change detected: $changed"
  build_and_restart
done
