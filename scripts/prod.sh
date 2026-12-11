#!/usr/bin/env bash
# NiuMa 生产环境运维脚本：单二进制 + systemd 用户服务 + PostgreSQL 容器。
# 流程与验证步骤见 docs/生产环境部署与迁移方案.md。
# 用法：scripts/prod.sh <命令> [选项]
#   init                初始化 NIUMA_HOME：生成配置与数据库口令，安装服务单元与备份定时器，启动 PostgreSQL
#   deploy              构建并上线当前提交：备份库 → 切换 current → 重启 → 健康检查，失败时回退到上一版
#     --allow-dirty       允许工作区有未提交改动
#     --no-backup         跳过上线前的数据库备份
#     --no-rollback       健康检查失败时不自动回退
#   rollback [版本目录]  回退到最近的另一个版本（或 releases/ 下指定的目录名）
#   backup              备份数据库与关键数据文件
#   status              查看服务、当前版本、健康检查与数据库状态
# 环境变量：NIUMA_HOME（默认 ~/niuma）、NIUMA_SERVICE（niuma）、NIUMA_ADDR（:18488）、PG_PORT（25487）
set -euo pipefail

SELF="$(readlink -f "${BASH_SOURCE[0]}")"
REPO_ROOT="$(cd "$(dirname "$SELF")/.." && pwd -P)"
GO="${GO:-/usr/local/go/bin/go}"
COMMAND="${1:-}"
[ $# -gt 0 ] && shift

NIUMA_HOME="${NIUMA_HOME:-$HOME/niuma}"
SERVICE="${NIUMA_SERVICE:-niuma}"
ADDR="${NIUMA_ADDR:-:18488}"
PG_PORT="${PG_PORT:-25487}"
KEEP_RELEASES=5
BACKUP_KEEP_DAYS=14
HEALTH_TIMEOUT=90
HEALTH_URL="http://127.0.0.1:${ADDR##*:}/healthz"
UNIT_DIR="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"

log() { echo "==> $*"; }
die() { echo "错误：$*" >&2; exit 1; }

require_home() {
  [ -f "$NIUMA_HOME/.env" ] || die "$NIUMA_HOME 尚未初始化，请先执行 scripts/prod.sh init"
}

# 读取 .env 里的一个值。.env 由 init 生成，值都带双引号；这里不 source，避免口令里的特殊字符被 shell 解释。
env_get() {
  local raw
  raw="$(grep -m1 "^$1=" "$NIUMA_HOME/.env" | cut -d= -f2- || true)"
  raw="${raw#\"}"
  printf '%s' "${raw%\"}"
}

# 把 NIUMA_DATABASE_URL 拆成 libpq 的 PG* 变量，口令不会出现在进程参数里。
pg_env() {
  local url rest creds host
  url="$(env_get NIUMA_DATABASE_URL)"
  [ -n "$url" ] || die ".env 缺少 NIUMA_DATABASE_URL"
  rest="${url#*://}"
  creds="${rest%%@*}"
  host="${rest#*@}"
  PGUSER="${creds%%:*}"
  PGPASSWORD="${creds#*:}"
  PGHOST="${host%%:*}"
  host="${host#*:}"
  PGPORT="${host%%/*}"
  PGDATABASE="${host#*/}"
  PGDATABASE="${PGDATABASE%%\?*}"
  export PGUSER PGPASSWORD PGHOST PGPORT PGDATABASE
}

pg_ready() {
  pg_isready -q -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" -d "$PGDATABASE" 2>/dev/null
}

compose() { (cd "$NIUMA_HOME" && docker compose "$@"); }

# 等到健康检查通过，再观察几秒，排除刚监听就崩溃的情况。
wait_healthy() {
  local waited=0
  until curl -fsS -m 5 "$HEALTH_URL" >/dev/null 2>&1; do
    [ "$waited" -lt "$HEALTH_TIMEOUT" ] || return 1
    sleep 3
    waited=$((waited + 3))
  done
  sleep 5
  systemctl --user is-active --quiet "$SERVICE.service" && curl -fsS -m 5 "$HEALTH_URL" >/dev/null 2>&1
}

# 原子切换 current 软链。
switch_release() {
  [ -x "$1/niuma" ] || die "$1 里没有可执行的 niuma"
  ln -sfn "$1" "$NIUMA_HOME/.current.tmp"
  mv -Tf "$NIUMA_HOME/.current.tmp" "$NIUMA_HOME/current"
}

current_release() {
  [ -L "$NIUMA_HOME/current" ] && readlink -f "$NIUMA_HOME/current"
}

render() {
  sed -e "s|@NIUMA_HOME@|$NIUMA_HOME|g" -e "s|@PROD_PATH@|$PROD_PATH|g" "$1" > "$2"
}

cmd_init() {
  local password waited
  command -v openssl >/dev/null 2>&1 || die "找不到 openssl"
  command -v docker >/dev/null 2>&1 || die "找不到 docker"
  command -v systemctl >/dev/null 2>&1 || die "找不到 systemctl"

  mkdir -p "$NIUMA_HOME"
  # 一律用真实路径：沙箱容器挂载的是宿主机路径，不希望里面出现软链。
  NIUMA_HOME="$(cd "$NIUMA_HOME" && pwd -P)"
  mkdir -p "$NIUMA_HOME"/{bin,config,releases,data,pgdata,backup/db,backup/data}
  # 沙箱以 uid 10001 运行，需要能逐级进入数据目录。
  chmod 755 "$NIUMA_HOME"

  if [ ! -f "$NIUMA_HOME/.env" ]; then
    log "生成 $NIUMA_HOME/.env"
    password="$(openssl rand -hex 24)"
    env_content="PG_PASSWORD=\"$password\"
PG_PORT=\"$PG_PORT\"
NIUMA_DATABASE_URL=\"postgres://niuma:$password@127.0.0.1:$PG_PORT/niuma?sslmode=disable\""
    for name in http_proxy https_proxy no_proxy; do
      [ -n "${!name:-}" ] && env_content+=$'\n'"$name=\"${!name}\""
    done
    (umask 077; printf '%s\n' "$env_content" > "$NIUMA_HOME/.env")
  else
    log "沿用已有的 $NIUMA_HOME/.env"
  fi

  if [ ! -f "$NIUMA_HOME/config/niuma.yaml" ]; then
    log "生成 $NIUMA_HOME/config/niuma.yaml"
    cat > "$NIUMA_HOME/config/niuma.yaml" <<EOF
# NiuMa 生产配置，由 scripts/prod.sh init 生成。模型、LDAP 等设置在 Web 的系统设置里维护，
# 保存在 data/system_config.yaml，启动时覆盖本文件里对应的段落。
server:
  addr: "$ADDR"
  # 对外根地址以 data/system_config.yaml 里保存的值为准，这里留空。
  public_base_url: ""
  # 必须为 false：内置默认值是 true，开着会往生产库灌入 ERP 演示项目。
  dev_seed: false
storage:
  data_dir: "$NIUMA_HOME/data"
sandbox:
  default_image: "niuma-agent-runtime:3.12"
EOF
  fi

  if [ ! -f "$NIUMA_HOME/docker-compose.yml" ]; then
    cp "$REPO_ROOT/deploy/native/docker-compose.yml" "$NIUMA_HOME/docker-compose.yml"
  fi

  if command -v dws >/dev/null 2>&1; then
    # dws 装在 nvm 的 node 目录下，不在系统 PATH 里。
    PROD_PATH="$(cd "$(dirname "$(command -v dws)")" && pwd -P):/usr/local/bin:/usr/bin:/bin"
  else
    PROD_PATH="/usr/local/bin:/usr/bin:/bin"
    echo "警告：找不到 dws，钉钉 dws 拉取功能将不可用" >&2
  fi
  mkdir -p "$UNIT_DIR"
  render "$REPO_ROOT/deploy/native/niuma.service.in" "$UNIT_DIR/$SERVICE.service"
  render "$REPO_ROOT/deploy/native/niuma-backup.service.in" "$UNIT_DIR/$SERVICE-backup.service"
  cp "$REPO_ROOT/deploy/native/niuma-backup.timer" "$UNIT_DIR/$SERVICE-backup.timer"
  install -m 755 "$SELF" "$NIUMA_HOME/bin/prod.sh"
  systemctl --user daemon-reload

  log "启动 PostgreSQL"
  compose up -d
  pg_env
  waited=0
  until pg_ready; do
    [ "$waited" -lt 60 ] || die "PostgreSQL 在 60 秒内没有就绪：docker compose -f $NIUMA_HOME/docker-compose.yml logs"
    sleep 2
    waited=$((waited + 2))
  done
  # pgdata 已存在时 PostgreSQL 不会改口令。.env 若被重新生成就会对不上，而 pg_isready 不校验口令，
  # 所以这里真实连一次，当场发现。
  psql -Atc 'select 1' >/dev/null 2>&1 || die "数据库口令校验失败：pgdata 已存在，但与 .env 里的口令不一致"

  log "初始化完成：$NIUMA_HOME"
  echo "首次上线前还需要恢复数据库并迁移 data/，见 docs/生产环境部署与迁移方案.md；之后执行 scripts/prod.sh deploy。"
}

cmd_deploy() {
  local allow_dirty=0 no_backup=0 no_rollback=0 commit dirty="" id release previous
  while [ $# -gt 0 ]; do
    case "$1" in
      --allow-dirty) allow_dirty=1 ;;
      --no-backup) no_backup=1 ;;
      --no-rollback) no_rollback=1 ;;
      *) die "未知选项：$1" ;;
    esac
    shift
  done
  require_home
  case "$SELF" in
    "$NIUMA_HOME"/bin/*) die "请在源码仓库里执行 scripts/prod.sh deploy" ;;
  esac
  [ -f "$UNIT_DIR/$SERVICE.service" ] || die "服务单元未安装，请先执行 scripts/prod.sh init"
  command -v pnpm >/dev/null 2>&1 || die "找不到 pnpm"
  [ -x "$GO" ] || die "找不到 Go：$GO"

  if [ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]; then
    [ "$allow_dirty" = 1 ] || die "工作区有未提交改动。生产版本必须对应一个提交；确实需要时加 --allow-dirty"
    dirty="-dirty"
  fi
  commit="$(git -C "$REPO_ROOT" rev-parse --short HEAD)"

  pg_env
  pg_ready || die "PostgreSQL 不可用"

  id="$(date +%Y%m%d-%H%M%S)-$commit$dirty"
  release="$NIUMA_HOME/releases/$id"
  log "构建前端"
  (cd "$REPO_ROOT/web" && pnpm build)
  log "构建二进制"
  mkdir -p "$release"
  (cd "$REPO_ROOT" && "$GO" build -tags embedweb -o "$release/niuma" ./cmd/niuma)
  printf 'commit=%s%s\nbuilt_at=%s\n' "$commit" "$dirty" "$(date '+%Y-%m-%d %H:%M:%S')" > "$release/BUILD"

  [ "$no_backup" = 1 ] || cmd_backup pre-upgrade
  previous="$(current_release || true)"

  log "切换到 $id 并重启 $SERVICE"
  switch_release "$release"
  systemctl --user restart "$SERVICE.service"

  if wait_healthy; then
    # 上线成功后才设为开机自启；首次上线时这一步同时启用每日备份。
    systemctl --user enable "$SERVICE.service" "$SERVICE-backup.timer" >/dev/null 2>&1
    systemctl --user start "$SERVICE-backup.timer"
    install -m 755 "$SELF" "$NIUMA_HOME/bin/prod.sh"
    prune_releases
    log "上线成功：$id"
    echo "健康检查：$HEALTH_URL    日志：journalctl --user -u $SERVICE -f"
  else
    journalctl --user -u "$SERVICE.service" -n 40 --no-pager >&2 || true
    if [ -n "$previous" ] && [ "$no_rollback" = 0 ]; then
      log "健康检查失败，回退到 $(basename "$previous")"
      switch_release "$previous"
      # 删掉失败的版本，否则之后 rollback 会把“最近的另一个版本”又选回它。
      rm -rf "$release"
      systemctl --user restart "$SERVICE.service"
      if wait_healthy; then die "上线失败，已回退到 $(basename "$previous")"; fi
      die "上线失败，回退后仍不健康。立即查看日志：journalctl --user -u $SERVICE"
    fi
    die "上线失败，没有可回退的版本。立即查看日志：journalctl --user -u $SERVICE"
  fi
}

prune_releases() {
  local cur dir
  cur="$(current_release || true)"
  ls -1dt "$NIUMA_HOME"/releases/*/ 2>/dev/null | tail -n +"$((KEEP_RELEASES + 1))" | while read -r dir; do
    dir="${dir%/}"
    [ "$dir" != "$cur" ] || continue
    rm -rf "$dir"
    log "清理旧版本 $(basename "$dir")"
  done
}

cmd_rollback() {
  local target="" dir cur
  require_home
  cur="$(current_release || true)"
  if [ $# -gt 0 ]; then
    target="$NIUMA_HOME/releases/$1"
    [ -d "$target" ] || die "找不到版本：$1"
  else
    for dir in $(ls -1dt "$NIUMA_HOME"/releases/*/ 2>/dev/null); do
      dir="${dir%/}"
      if [ "$dir" != "$cur" ]; then
        target="$dir"
        break
      fi
    done
    [ -n "$target" ] || die "没有可回退的版本"
  fi
  log "回退到 $(basename "$target") 并重启 $SERVICE"
  switch_release "$target"
  systemctl --user restart "$SERVICE.service"
  if wait_healthy; then
    log "已回退到 $(basename "$target")"
    echo "注意：回退不会还原数据库。如果失败的版本执行过新的数据库迁移，先从 backup/db 恢复。"
  else
    journalctl --user -u "$SERVICE.service" -n 40 --no-pager >&2 || true
    die "回退后仍不健康。立即查看日志：journalctl --user -u $SERVICE"
  fi
}

# 备份数据库和不可再生的数据文件。repos/ 可以重新克隆，worktrees/ 会自动重建，都不备份。
cmd_backup() {
  local stamp items=() p
  require_home
  stamp="$(date +%Y%m%d-%H%M%S)"
  [ $# -eq 0 ] || stamp="$stamp-$1"
  pg_env
  pg_ready || die "PostgreSQL 不可用"
  mkdir -p "$NIUMA_HOME/backup/db" "$NIUMA_HOME/backup/data"
  pg_dump -Fc -f "$NIUMA_HOME/backup/db/niuma-$stamp.custom"
  for p in kb memory attachments agent_sessions dws/profiles.json dws/identity.json system_config.yaml ticket-link.key dingtalk_state.json; do
    [ -e "$NIUMA_HOME/data/$p" ] && items+=("$p")
  done
  if [ ${#items[@]} -gt 0 ]; then
    tar -czf "$NIUMA_HOME/backup/data/niuma-data-$stamp.tar.gz" -C "$NIUMA_HOME/data" "${items[@]}"
  fi
  find "$NIUMA_HOME/backup" -type f -mtime +"$BACKUP_KEEP_DAYS" -delete
  log "备份完成：$stamp"
}

cmd_status() {
  local cur
  require_home
  echo "目录：$NIUMA_HOME"
  cur="$(current_release || true)"
  if [ -n "$cur" ]; then
    echo "当前版本：$(basename "$cur")"
    sed 's/^/  /' "$cur/BUILD" 2>/dev/null || true
  else
    echo "当前版本：尚未上线"
  fi
  echo "服务：$(systemctl --user is-active "$SERVICE.service" 2>&1)，开机自启：$(systemctl --user is-enabled "$SERVICE.service" 2>&1)"
  if curl -fsS -m 5 "$HEALTH_URL" >/dev/null 2>&1; then echo "健康检查：正常"; else echo "健康检查：不通"; fi
  compose ps
  pg_env
  psql -Atc "select '数据库：'||current_database()||'，'||pg_size_pretty(pg_database_size(current_database()))"
  echo "最近备份：$(ls -1t "$NIUMA_HOME"/backup/db/*.custom 2>/dev/null | head -1 || echo 无)"
  echo "日志：journalctl --user -u $SERVICE -f"
}

case "$COMMAND" in
  init) cmd_init "$@" ;;
  deploy) cmd_deploy "$@" ;;
  rollback) cmd_rollback "$@" ;;
  backup) cmd_backup "$@" ;;
  status) cmd_status "$@" ;;
  *)
    sed -n '2,13p' "$SELF" | sed 's/^# \{0,1\}//'
    exit 1
    ;;
esac
