#!/usr/bin/env bash
set -euo pipefail

# Meridian Relay 一键安装脚本
# 支持: install / update / uninstall

_detect_repo_from_git() {
    local remote
    remote=$(git -C "$(dirname -- "$0")" remote get-url origin 2>/dev/null || true)
    printf '%s\n' "$remote" | sed -n 's|.*github\.com[:/]\([^/][^/]*/[^/.][^.]*\).*|\1|p' | head -1
}
REPO="${MERIDIAN_REPO:-}"
if [ -z "$REPO" ]; then
    REPO=$(_detect_repo_from_git)
fi
[ -n "$REPO" ] || REPO="holll/Meridian"

INSTALL_DIR="${MERIDIAN_INSTALL_DIR:-/opt/meridian/relay}"
DATA_DIR="${MERIDIAN_DATA_DIR:-/opt/meridian/relay}"
SERVICE_FILE="${MERIDIAN_SERVICE_FILE:-/etc/systemd/system/meridian-relay.service}"
SERVICE_NAME="${MERIDIAN_SERVICE_NAME:-meridian-relay}"
BIN_NAME="meridian-relay"
SERVICE_USER="meridian-relay"
ROOT_GROUP="${MERIDIAN_ROOT_GROUP:-$(id -gn 0 2>/dev/null || printf 'root')}"
ASSUME_YES="${MERIDIAN_ASSUME_YES:-0}"

# Relay node configuration — when all of MASTER_URL/RELAY_TOKEN/RELAY_NAME are
# provided, installation runs non-interactively (supports -y / automation).
MASTER_URL="${MASTER_URL:-}"
RELAY_TOKEN="${RELAY_TOKEN:-}"
RELAY_NAME="${RELAY_NAME:-}"
RELAY_ISP="${RELAY_ISP:-}"
RELAY_PORT="${RELAY_PORT:-9091}"

PREVIOUS_BIN="${INSTALL_DIR}/${BIN_NAME}.previous"
ROOT_PREFIX=()

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[0;33m'
CYAN='\033[0;36m'
NC='\033[0m'

info() { printf "${CYAN}[INFO]${NC} %s\n" "$*"; }
ok()   { printf "${GREEN}[OK]${NC} %s\n" "$*"; }
warn() { printf "${YELLOW}[WARN]${NC} %s\n" "$*"; }
fail() { printf "${RED}[ERROR]${NC} %s\n" "$*" >&2; exit 1; }

need_cmd() { command -v "$1" >/dev/null 2>&1 || fail "缺少必要命令: $1"; }

init_privilege() {
    if [ "${EUID}" -eq 0 ]; then
        ROOT_PREFIX=()
        return
    fi
    need_cmd sudo
    sudo -v
    ROOT_PREFIX=(sudo)
}

as_root() { "${ROOT_PREFIX[@]}" "$@"; }

is_systemd() {
    [ "$(uname -s)" = "Linux" ] && [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1
}

service_is_active() {
    is_systemd && systemctl is-active --quiet "$SERVICE_NAME"
}

ensure_service_account() {
    need_cmd getent
    need_cmd useradd
    local shell=/usr/sbin/nologin
    [ -x "$shell" ] || shell=/sbin/nologin
    [ -x "$shell" ] || fail "找不到 nologin，无法创建专用服务账号"
    if ! getent passwd "$SERVICE_USER" >/dev/null; then
        ! getent group "$SERVICE_USER" >/dev/null || fail "服务组 $SERVICE_USER 已存在但缺少对应用户"
        as_root useradd --system --user-group --no-create-home --home-dir /nonexistent --shell "$shell" "$SERVICE_USER"
    fi
    if ! [ "$(id -u "$SERVICE_USER")" -ne 0 ] || [ "$(id -gn "$SERVICE_USER")" != "$SERVICE_USER" ] \
        || [ "$(getent passwd "$SERVICE_USER" | cut -d: -f7)" != "$shell" ]; then
        fail "账号 $SERVICE_USER 不是预期的非 root、不可登录专用账号"
    fi
}

ask_yes_no() {
    local prompt="$1" default_yes="${2:-0}" answer
    [ "$ASSUME_YES" = "1" ] && return 0
    if [ "$default_yes" = "1" ]; then
        read -r -p "$(printf "${CYAN}%s [Y/n]:${NC} " "$prompt")" answer
        [[ "$answer" != "n" && "$answer" != "N" ]]
    else
        read -r -p "$(printf "${CYAN}%s [y/N]:${NC} " "$prompt")" answer
        [[ "$answer" = "y" || "$answer" = "Y" ]]
    fi
}

detect_platform() {
    local os arch
    os=$(uname -s | tr '[:upper:]' '[:lower:]')
    arch=$(uname -m)
    case "$os" in
        linux) os="linux" ;;
        darwin) os="darwin" ;;
        *) fail "不支持的操作系统: $os" ;;
    esac
    case "$arch" in
        x86_64|amd64) arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
        *) fail "不支持的架构: $arch" ;;
    esac
    printf '%s-%s\n' "$os" "$arch"
}

valid_version() {
    [[ "$1" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.-]+)?$ ]]
}

get_latest_version() {
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 --retry 3 \
        --connect-timeout 15 -fsSL "https://api.github.com/repos/${REPO}/releases/latest" 2>/dev/null \
        | grep '"tag_name"' | head -1 | sed 's/.*"tag_name": *"//;s/".*//'
}

resolve_latest_version() {
    local version
    info "获取最新 Release..." >&2
    version=$(get_latest_version) || true
    valid_version "$version" || fail "无法获取有效的最新 Release 版本: ${version:-<empty>}"
    printf '%s\n' "$version"
}

root_managed_path() {
    local owner mode
    read -r owner mode < <(stat -c '%u %a' -- "$1") || return 1
    [ "$owner" = 0 ] && [[ "$mode" =~ ^[0-7]{3,4}$ ]] && (( (8#$mode & 022) == 0 ))
}

trusted_install_directory() {
    local dir="$INSTALL_DIR"
    [[ "$dir" == /* && "$dir" != / && "$(realpath -m -- "$dir")" == "$dir" ]] || return 1
    while [ "$dir" != / ]; do
        [ -d "$dir" ] && root_managed_path "$dir" || return 1
        dir=$(dirname -- "$dir")
    done
}

trusted_installed_binary() {
    local binary="${INSTALL_DIR}/${BIN_NAME}"
    trusted_install_directory && [ ! -L "$binary" ] && [ -f "$binary" ] && [ -x "$binary" ] && root_managed_path "$binary"
}

get_current_version() {
    if trusted_installed_binary; then
        "${INSTALL_DIR}/${BIN_NAME}" --version 2>/dev/null || printf '已安装（版本未知）\n'
    elif [ -e "${INSTALL_DIR}/${BIN_NAME}" ] || [ -L "${INSTALL_DIR}/${BIN_NAME}" ]; then
        printf '已安装（权限不可信，未执行）\n'
    else
        printf '\n'
    fi
}

download() {
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 \
        --retry 3 --retry-delay 2 --connect-timeout 15 -fsSL "$1" -o "$2"
}

sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        fail "缺少 sha256sum 或 shasum，无法校验下载文件"
    fi
}

generate_secret() {
    if command -v openssl >/dev/null 2>&1; then
        openssl rand -hex 32
    else
        od -An -N32 -tx1 /dev/urandom | tr -d ' \n'
    fi
}

DOWNLOADED_BINARY=""
download_release_binary() {
    local version="$1" tmp_dir="$2" suffix asset binary_file checksum_file expected actual
    suffix=$(detect_platform)
    asset="${BIN_NAME}-${suffix}"
    binary_file="${tmp_dir}/${asset}"
    checksum_file="${tmp_dir}/SHA256SUMS"
    info "下载 Meridian Relay ${version} (${suffix})..."
    download "https://github.com/${REPO}/releases/download/${version}/${asset}" "$binary_file" \
        || fail "二进制下载失败，请检查网络和 Release"
    download "https://github.com/${REPO}/releases/download/${version}/SHA256SUMS" "$checksum_file" \
        || fail "SHA256SUMS 下载失败；已停止安装"
    expected=$(awk -v file="$asset" '$2 == file || $2 == "*" file { print $1; exit }' "$checksum_file")
    printf '%s' "$expected" | grep -Eq '^[[:xdigit:]]{64}$' \
        || fail "SHA256SUMS 中缺少 ${asset} 的有效校验值"
    actual=$(sha256_file "$binary_file")
    expected=$(printf '%s' "$expected" | tr '[:upper:]' '[:lower:]')
    actual=$(printf '%s' "$actual" | tr '[:upper:]' '[:lower:]')
    [ "$expected" = "$actual" ] || fail "下载文件 SHA-256 校验失败"
    chmod 0755 "$binary_file"
    DOWNLOADED_BINARY="$binary_file"
    ok "SHA-256 校验通过"
}

env_file_path() { printf '%s/.env\n' "$DATA_DIR"; }

prompt_relay_config() {
    local scratch="$1" master_url relay_token relay_name relay_isp
    if [ -n "$MASTER_URL" ] && [ -n "$RELAY_TOKEN" ] && [ -n "$RELAY_NAME" ]; then
        master_url=$(printf '%s' "$MASTER_URL" | sed 's|/$||')
        relay_token=$RELAY_TOKEN
        relay_name=$RELAY_NAME
        relay_isp=$RELAY_ISP
        info "使用环境变量配置节点（MASTER_URL / RELAY_TOKEN / RELAY_NAME）"
    else
        [ "$ASSUME_YES" = "1" ] \
            && fail "非交互模式缺少配置，请提供 MASTER_URL、RELAY_TOKEN、RELAY_NAME 环境变量"
        printf '\n%s\n\n' "请配置 Relay 节点参数（首次安装必填）："
        read -r -p "Master 面板地址（如 https://panel.example.com）: " master_url
        master_url=$(printf '%s' "$master_url" | sed 's|/$||')
        [ -n "$master_url" ] || fail "MASTER_URL 不能为空"
        read -r -s -p "RELAY_TOKEN（与 Master 配置完全一致）: " relay_token
        printf '\n'
        [ -n "$relay_token" ] || fail "RELAY_TOKEN 不能为空"
        read -r -p "节点名称（全局唯一，如 Unicom-SH）: " relay_name
        [ -n "$relay_name" ] || fail "RELAY_NAME 不能为空"
        read -r -p "运营商标识（可选，如 telecom/unicom/mobile/hk/oversea，回车跳过）: " relay_isp
    fi

    local env_file env_tmp
    env_file=$(env_file_path)
    env_tmp="${scratch}/relay.env"
    prepare_root_directory "$DATA_DIR"
    {
        printf 'PORT=%s\n' "$RELAY_PORT"
        printf 'PANEL_BIND_ADDR=0.0.0.0\n'
        printf 'MASTER_URL=%s\n' "$master_url"
        printf 'RELAY_TOKEN=%s\n' "$relay_token"
        printf 'RELAY_NAME=%s\n' "$relay_name"
        if [ -n "$relay_isp" ]; then
            printf 'RELAY_ISP=%s\n' "$relay_isp"
        fi
    } > "$env_tmp"
    chmod 0600 "$env_tmp"
    as_root install -o root -g root -m 0600 "$env_tmp" "${env_file}.install"
    rm -f -- "$env_tmp"
    as_root mv -f "${env_file}.install" "$env_file"
    ok "已创建配置: $env_file"
}

write_systemd_service() {
    is_systemd || return 0
    ensure_service_account
    local dir service_tmp
    for dir in "$INSTALL_DIR" "$DATA_DIR"; do
        [ "$(realpath -e -- "$dir")" = "$dir" ] || fail "目录不得经由符号链接: $dir"
        [ "$(as_root stat -c %u -- "$dir")" = 0 ] || fail "目录必须由 root 管理: $dir"
        as_root chmod 0755 "$dir"
    done
    as_root test -L "$(env_file_path)" && fail "拒绝使用符号链接配置文件"
    as_root chown "root:$ROOT_GROUP" "$(env_file_path)"
    as_root chmod 0600 "$(env_file_path)"
    service_tmp=$(mktemp)
    cat > "$service_tmp" <<SVCEOF
[Unit]
Description=Meridian Relay distributed proxy node
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_USER}
UMask=0077
EnvironmentFile=${DATA_DIR}/.env
ExecStart=${INSTALL_DIR}/${BIN_NAME}
WorkingDirectory=${DATA_DIR}
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictSUIDSGID=true
LockPersonality=true
RestrictRealtime=true
RestrictNamespaces=true
CapabilityBoundingSet=
MemoryDenyWriteExecute=true
SystemCallArchitectures=native
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
SVCEOF
    as_root install -o root -g root -m 0644 "$service_tmp" "$SERVICE_FILE"
    rm -f -- "$service_tmp"
    as_root systemctl daemon-reload
}

relay_env_value() {
    # Read the protected systemd EnvironmentFile without evaluating it as shell.
    # shellcheck disable=SC2016 # $0 is an Awk field, not a shell expansion.
    as_root awk -v key="$1" '
        $0 ~ "^[[:space:]]*" key "[[:space:]]*=" {
            sub(/^[^=]*=[[:space:]]*/, ""); sub(/[[:space:]]*$/, ""); value = $0
        }
        END { gsub(/^["\047]|["\047]$/, "", value); print value }
    ' "$(env_file_path)"
}

health_url() {
    local port bind_addr
    port=$(relay_env_value PORT) || return 1
    bind_addr=$(relay_env_value PANEL_BIND_ADDR) || return 1
    port=${port:-9091}
    [[ "$port" =~ ^[0-9]{1,5}$ ]] && ((10#$port >= 1 && 10#$port <= 65535)) || return 1
    case "$bind_addr" in
        ''|0.0.0.0) bind_addr=127.0.0.1 ;;
        ::) bind_addr='[::1]' ;;
        *:*) [[ "$bind_addr" =~ ^[0-9A-Fa-f:.]+$ ]] || return 1; bind_addr="[$bind_addr]" ;;
        *) [[ "$bind_addr" =~ ^[0-9.]+$ ]] || return 1 ;;
    esac
    printf 'http://%s:%d/healthz\n' "$bind_addr" "$((10#$port))"
}

relay_ready_document() {
    local pair='"[a-z_]+":[0-9]+|"[a-z_]+":"[a-z0-9_]+"|"[a-z_]+":true|"[a-z_]+":false'
    local document_re="^\{($pair)(,($pair))*\}$"
    local ready_re='[,{]"ready":true[,}]' status_re='[,{]"status":"ok"[,}]' config_re='[,{]"last_config":[1-9][0-9]*[,}]'
    [[ "$1" =~ $document_re && "$1" =~ $ready_re && "$1" =~ $status_re && "$1" =~ $config_re ]]
}

wait_for_health() {
    local attempts="${1:-45}" url i code body response reason="no_response"
    url=$(health_url) || { warn "无法从保护的 .env 解析 Relay 监听地址" >&2; return 1; }
    for ((i = 1; i <= attempts; i++)); do
        if response=$(curl --noproxy '*' --globoff --proto '=http' --connect-timeout 1 --max-time 2 \
                --max-filesize 4096 -sS -w $'\n%{http_code}' -- "$url" 2>/dev/null); then
            code=${response##*$'\n'}
            body=${response%$'\n'*}
            body=${body%$'\n'} # encoding/json adds a trailing newline
            # Match the flat Relay readiness document, not an arbitrary 200
            # response or the mere existence of a running systemd process.
            if [ "$code" = "200" ] && relay_ready_document "$body"; then
                service_is_active && return 0
                reason="unit_not_active"
            else
                reason=$(printf '%s\n' "$body" | sed -nE 's/.*"config_error":"([a-z0-9_]+)".*/\1/p')
                [[ "$reason" =~ ^[a-z0-9_]{1,40}$ ]] || reason="http_${code}"
            fi
        fi
        [ "$i" -eq "$attempts" ] || sleep 1
    done
    warn "Relay 尚未完成配置同步 (${reason})；请检查 Master 地址/密钥和 journalctl -u ${SERVICE_NAME} -n 30" >&2
    return 1
}

legacy_installer_unit() {
    is_systemd && as_root grep -Fqx 'Description=Meridian Relay distributed proxy node' "$SERVICE_FILE" \
        && as_root grep -Fqx "ExecStart=${INSTALL_DIR}/${BIN_NAME}" "$SERVICE_FILE" \
        && as_root grep -Fqx "EnvironmentFile=${DATA_DIR}/.env" "$SERVICE_FILE" \
        && ! as_root grep -Eq '^[[:space:]]*(User|Group)=' "$SERVICE_FILE"
}

prepare_root_directory() {
    local dir="$1" parent
    [ "$(realpath -m -- "$dir")" = "$dir" ] || fail "目录必须是无符号链接的绝对路径: $dir"
    parent=$(dirname -- "$dir")
    if ! as_root test -d "$parent"; then
        prepare_root_directory "$parent"
    fi
    if ! as_root test -d "$dir"; then
        # mkdir must fail if a filesystem entry appeared since the test above.
        as_root mkdir -m 0755 -- "$dir" || fail "无法创建目录: $dir"
    fi
    [ "$(as_root stat -c %u -- "$dir")" = 0 ] || fail "目录必须由 root 管理: $dir"
}

lock_install_directory() {
    prepare_root_directory "$INSTALL_DIR"
    trusted_install_directory || fail "安装目录及其父目录必须由 root 拥有且禁止组或其他用户写入: $INSTALL_DIR"
    if [ "$(uname -s)" = "Linux" ]; then
        need_cmd flock
        # The open directory FD is inherited by flock and held for this entire
        # transaction. Renaming any binary or unit does not replace the lock.
        exec {INSTALL_LOCK_FD}< "$INSTALL_DIR" || fail "无法打开安装目录锁"
        flock -n "$INSTALL_LOCK_FD" || fail "另一 Meridian Relay 安装、更新或卸载正在处理此目录"
    fi
}

do_install() (
    local install_binary="${INSTALL_DIR}/${BIN_NAME}" version tmp_dir
    need_cmd curl
    need_cmd awk
    need_cmd grep
    need_cmd install
    need_cmd mktemp
    need_cmd sed
    need_cmd tr
    init_privilege
    lock_install_directory
    if [ -e "$install_binary" ] || [ -L "$install_binary" ]; then
        trusted_installed_binary || fail "拒绝执行权限不可信的现有二进制: $install_binary"
        info "检测到已安装的 Meridian Relay $(get_current_version)；install 不会更新，请使用 update"
        if is_systemd; then
            wait_for_health || fail "现有 Relay 尚未就绪，未报告安装成功"
        else
            warn "无 systemd，无法验证现有进程；请手动运行并检查 /healthz"
        fi
        return 0
    fi
    version=$(resolve_latest_version)
    tmp_dir=$(mktemp -d)
    trap 'rm -rf -- "$tmp_dir"' EXIT
    chmod 0700 "$tmp_dir"
    download_release_binary "$version" "$tmp_dir"
    as_root chmod 0755 "$INSTALL_DIR"
    as_root install -o root -g "$ROOT_GROUP" -m 0755 "$DOWNLOADED_BINARY" "${install_binary}.new"
    as_root mv -f "${install_binary}.new" "$install_binary"
    if ! as_root test -f "$(env_file_path)"; then
        prompt_relay_config "$tmp_dir"
    fi
    write_systemd_service
    if is_systemd; then
        as_root systemctl restart "$SERVICE_NAME" || fail "无法启动 Relay：请查看 journalctl -u ${SERVICE_NAME} -n 30"
        wait_for_health || fail "已写入程序与配置，但 Relay 未就绪；修正配置后重启服务再检查"
        as_root systemctl enable "$SERVICE_NAME" >/dev/null
        ok "Meridian Relay ${version} 已启动并完成配置同步"
    else
        warn "未检测到 systemd；仅安装二进制。请手动加载 ${DATA_DIR}/.env 后启动并检查 /healthz"
    fi
    printf '  数据目录: %s\n' "$DATA_DIR"
    printf '  配置文件: %s/.env\n' "$DATA_DIR"
)

relay_update_exit() {
    local exit_code="$1" rollback_ok=1
    trap - EXIT
    trap '' INT TERM
    if [ "$update_committed" = 0 ] && { [ "$binary_changed" = 1 ] || [ "$reload_needed" = 1 ]; }; then
        warn "Relay 更新未通过，正在恢复上次程序、服务单元和运行状态" >&2
        if [ "$has_systemd" = 1 ]; then
            as_root systemctl stop "$SERVICE_NAME" || rollback_ok=0
        fi
        if [ "$binary_changed" = 1 ]; then
            as_root mv -f -- "$update_stage/previous" "$current_binary" || rollback_ok=0
        fi
        if [ "$reload_needed" = 1 ]; then
            if as_root mv -f -- "$previous_unit" "$SERVICE_FILE"; then
                previous_unit=""
            else
                rollback_ok=0
            fi
            as_root systemctl daemon-reload || rollback_ok=0
        fi
        if [ "$was_active" = 1 ]; then
            if ! as_root systemctl start "$SERVICE_NAME" || ! service_is_active; then
                rollback_ok=0
            elif [ "$was_ready" = 1 ]; then
                wait_for_health 15 || rollback_ok=0
            else
                # A legacy response (or previously unhealthy service) does not
                # prove applied-config readiness. Restore only its known state.
                warn "旧版本未提供已就绪证明；仅验证已恢复运行，不报告配置已同步" >&2
            fi
        fi
        if [ "$rollback_ok" = 1 ]; then
            warn "已恢复上一版本及原服务运行状态" >&2
        else
            warn "自动恢复未完成；请检查 $update_stage、${previous_unit:-$SERVICE_FILE} 和 journalctl -u ${SERVICE_NAME} -n 30" >&2
        fi
        exit_code=1
    fi
    if [ "$rollback_ok" = 1 ]; then
        [ -z "$update_stage" ] || as_root rm -rf -- "$update_stage"
        [ -z "$previous_unit" ] || as_root rm -f -- "$previous_unit"
    fi
    [ -z "$download_stage" ] || rm -rf -- "$download_stage"
    exit "$exit_code"
}

do_update() (
    current_binary="${INSTALL_DIR}/${BIN_NAME}"
    update_stage="" download_stage="" previous_unit=""
    update_committed=0 binary_changed=0 reload_needed=0 was_active=0 was_ready=0 has_systemd=0
    local current_version latest_version migrate_unit=0
    need_cmd curl
    need_cmd mktemp
    init_privilege
    lock_install_directory
    [ -e "$current_binary" ] || fail "Meridian Relay 尚未安装，请先运行 install"
    trusted_installed_binary || fail "拒绝执行或更新权限不可信的二进制: $current_binary"
    current_version=$(get_current_version)
    latest_version=$(resolve_latest_version)
    if is_systemd; then
        has_systemd=1
        if legacy_installer_unit; then migrate_unit=1; fi
    fi
    if [ "$current_version" = "$latest_version" ] && [ "$migrate_unit" = "0" ]; then
        ok "无需替换二进制，当前已是最新版本: $latest_version"
        return 0
    fi

    trap 'relay_update_exit "$?"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    download_stage=$(mktemp -d)
    chmod 0700 "$download_stage"
    download_release_binary "$latest_version" "$download_stage"
    update_stage=$(as_root mktemp -d -- "${INSTALL_DIR}/.relay-update.XXXXXX")
    # The old executable remains at ExecStart until the verified replacement
    # is renamed over it. Both recovery and replacement are on this filesystem.
    as_root cp -p -- "$current_binary" "$update_stage/previous"
    as_root install -o root -g "$ROOT_GROUP" -m 0755 "$DOWNLOADED_BINARY" "$update_stage/candidate"
    if [ "$has_systemd" = 1 ] && service_is_active; then
        was_active=1
        if wait_for_health 1 >/dev/null 2>&1; then was_ready=1; fi
    fi
    if [ "$migrate_unit" = 1 ]; then
        ! as_root test -L "$SERVICE_FILE" || fail "拒绝迁移符号链接服务单元: $SERVICE_FILE"
        previous_unit=$(as_root mktemp -- "${SERVICE_FILE}.rollback.XXXXXX")
        as_root cp -p -- "$SERVICE_FILE" "$previous_unit"
        reload_needed=1
        write_systemd_service
    fi

    binary_changed=1
    as_root mv -f -- "$update_stage/candidate" "$current_binary"
    if [ "$has_systemd" = 1 ]; then
        as_root systemctl restart "$SERVICE_NAME" || fail "新版本启动失败"
        wait_for_health || fail "新版本未就绪"
        if [ "$was_active" = 0 ]; then
            as_root systemctl stop "$SERVICE_NAME" || fail "无法恢复原服务停止状态"
        fi
    fi
    # Publish a backup without consuming the rollback copy until commit.
    as_root cp -p -- "$update_stage/previous" "$update_stage/backup"
    as_root mv -f -- "$update_stage/backup" "$PREVIOUS_BIN"
    update_committed=1
    if [ "$has_systemd" = 0 ]; then
        warn "二进制已替换为 $latest_version；未自动重启，请手动重启服务并检查 /healthz"
    elif [ "$was_active" = 0 ]; then
        ok "已更新到 $latest_version 并通过配置同步检查；服务已恢复停止状态"
    else
        ok "已更新到 $latest_version，服务已重启并完成配置同步"
    fi
)

do_uninstall() (
    init_privilege
    if [ -d "$INSTALL_DIR" ]; then lock_install_directory; fi
    warn "即将卸载 Meridian Relay"
    [ "$ASSUME_YES" = "1" ] || ask_yes_no "确认卸载？" 0 || { info "已取消"; return 0; }
    if is_systemd && [ -f "$SERVICE_FILE" ]; then
        as_root systemctl stop "$SERVICE_NAME" 2>/dev/null || true
        as_root systemctl disable "$SERVICE_NAME" 2>/dev/null || true
        as_root rm -f -- "$SERVICE_FILE"
        as_root systemctl daemon-reload
    fi
    as_root rm -f -- "${INSTALL_DIR}/${BIN_NAME}" "$PREVIOUS_BIN" \
        "${INSTALL_DIR}/${BIN_NAME}.new"
    local remove_data=0
    if [ "$ASSUME_YES" != "1" ]; then
        ask_yes_no "是否同时删除数据目录 ${DATA_DIR}（包含配置）？" 0 && remove_data=1
    fi
    if [ "$remove_data" = "1" ] && [ -d "$DATA_DIR" ]; then
        as_root rm -rf -- "$DATA_DIR"
        ok "数据目录已删除"
    else
        info "数据目录已保留: $DATA_DIR"
    fi
    ok "Meridian Relay 已卸载"
)

usage() {
    cat <<'USAGE'
Meridian Relay 一键安装工具

用法:
  install-relay.sh install    首次安装最新版本（交互输入节点参数）
  install-relay.sh update     更新到最新 Release
  install-relay.sh uninstall  卸载节点程序
  install-relay.sh help       显示本帮助

节点配置（环境变量，齐备时跳过交互输入）:
  MASTER_URL              Master 面板地址，如 https://panel.example.com
  RELAY_TOKEN             与 Master 配置完全一致的共享密钥
  RELAY_NAME              节点名称（全局唯一）
  RELAY_ISP               运营商标识（可选: telecom/unicom/mobile/hk/oversea）
  RELAY_PORT              节点监听端口（默认 9091）

安装参数:
  MERIDIAN_REPO           GitHub 仓库（默认从 git remote 自动检测或使用 holll/Meridian）
  MERIDIAN_INSTALL_DIR    二进制安装目录（默认 /opt/meridian/relay）
  MERIDIAN_DATA_DIR       数据/配置目录（默认 /opt/meridian/relay）
  MERIDIAN_SERVICE_FILE   systemd 服务文件路径（默认 /etc/systemd/system/meridian-relay.service）
  MERIDIAN_ASSUME_YES=1   非交互模式（需配合 MASTER_URL/RELAY_TOKEN/RELAY_NAME 使用）

示例（非交互一行安装）:
  env MASTER_URL=https://panel.example.com RELAY_TOKEN=xxx RELAY_NAME=my-node \
      ./install-relay.sh install
USAGE
}

main_menu() {
    local current choice
    current=$(get_current_version)
    printf '\nMeridian Relay 安装工具\n'
    printf '  当前版本: %s\n\n' "${current:-未安装}"
    printf '  1) 安装\n'
    printf '  2) 更新到最新版\n'
    printf '  3) 卸载\n'
    printf '  0) 退出\n\n'
    read -r -p "请选择 [0-3]: " choice
    case "$choice" in
        1) do_install ;;
        2) do_update ;;
        3) do_uninstall ;;
        0) exit 0 ;;
        *) fail "无效选项" ;;
    esac
}

run_cli() {
    local action="${1:-menu}"
    [ "$#" -eq 0 ] || shift
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -y|--yes) ASSUME_YES=1 ;;
            -h|--help) action="help" ;;
            *) fail "未知参数: $1" ;;
        esac
        shift
    done
    case "$action" in
        install)   do_install ;;
        update)    do_update ;;
        uninstall) do_uninstall ;;
        help)      usage ;;
        menu)      main_menu ;;
        *) fail "未知操作: $action（仅支持 install、update、uninstall、help）" ;;
    esac
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    run_cli "$@"
fi
