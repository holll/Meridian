#!/usr/bin/env bash
# Exercise the real update transaction with a fake systemd service and files.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
repo="$PWD"
work=$(mktemp -d /tmp/meridian-master-update.XXXXXXXX)
[[ "$(realpath -- "$work")" == "$work" && "$work" == /tmp/meridian-master-update.* ]]
trap 'rm -rf -- "$work"' EXIT

fixture_binary() {
    printf '#!/bin/bash\nprintf "%%s\\n" %q\n' "$2" > "$1"
    chmod 0755 "$1"
}

exercise() (
    set -e
    local dir="$1" active="$2" failure="$3"
    # shellcheck source=../install.sh
    source "$repo/install.sh"
    export TMPDIR="$dir"
    INSTALL_DIR="$dir/bin"
    DATA_DIR="$dir/data"
    BACKUP_DIR="$dir/backups"
    SERVICE_FILE="$dir/meridian.service"
    PREVIOUS_BIN="$INSTALL_DIR/$BIN_NAME.previous"
    mkdir -p -- "$INSTALL_DIR" "$DATA_DIR"
    printf 'legacy unit\n' > "$SERVICE_FILE"
    printf 'settings\n' > "$DATA_DIR/.env"
    printf '%s\n' "$active" > "$dir/active"
    fixture_binary "$INSTALL_DIR/$BIN_NAME" v2.8.4
    init_privilege() { :; }
    is_systemd() { return 0; }
    service_is_active() { [[ $(<"$dir/active") == 1 ]]; }
    legacy_installer_unit() { return 0; }
    prepare_service_data() { :; }
    as_root() {
        case "$1" in
            systemctl)
                printf '%s\n' "$2" >> "$dir/events"
                case "$2" in
                    stop) printf '0\n' > "$dir/active" ;;
                    start)
                        [[ -x "$INSTALL_DIR/$BIN_NAME" ]] || return 1
                        printf '1\n' > "$dir/active"
                        ;;
                    daemon-reload) : ;;
                    *) return 1 ;;
                esac ;;
            stat) printf '0 755\n' ;;
            install) cp -- "${@: -2:1}" "${@: -1}" && chmod "$7" "${@: -1}" ;;
            *) "$@" ;;
        esac
    }
    resolve_latest_version() { printf 'v2.9.0\n'; }
    download_release_binary() {
        DOWNLOADED_BINARY="$2/download"
        fixture_binary "$DOWNLOADED_BINARY" "$1"
    }
    create_backup_archive() {
        ! service_is_active || return 1
        LAST_BACKUP_PATH="$dir/archive"
        cp -- "$DATA_DIR/.env" "$LAST_BACKUP_PATH"
    }
    wait_for_health() {
        service_is_active || return 1
        if [[ $(get_current_version) == v2.8.4 ]]; then
            [[ $(<"$SERVICE_FILE") == 'legacy unit' ]] || return 1
            [[ "$failure" != broken ]]
        else
            [[ "$failure" == none ]]
        fi
    }
    if [[ "$failure" == lock ]]; then
        lock_install_directory
    fi
    do_update
)

# Do not invoke exercise inside a conditional: that disables errexit inside it.
set +e
exercise "$work/fail" 1 health > "$work/fail-output" 2>&1 & pid=$!
wait "$pid"; failed=$?
exercise "$work/broken" 1 broken > "$work/broken-output" 2>&1 & pid=$!
wait "$pid"; broken=$?
exercise "$work/ok" 0 none > "$work/ok-output" 2>&1 & pid=$!
wait "$pid"; updated=$?
exercise "$work/lock" 1 lock > "$work/lock-output" 2>&1 & pid=$!
wait "$pid"; locked=$?
set -e

[[ "$failed" == 1 && "$broken" == 1 && "$updated" == 0 && "$locked" == 1 ]]
[[ $("$work/fail/bin/meridian" --version) == v2.8.4 && $(<"$work/fail/meridian.service") == 'legacy unit' && $(<"$work/fail/active") == 1 ]]
[[ $("$work/ok/bin/meridian" --version) == v2.9.0 && $("$work/ok/bin/meridian.previous" --version) == v2.8.4 && $(<"$work/ok/active") == 0 ]]
[[ ! -e "$work/lock/events" ]]
grep -Fq '已恢复更新前的程序及服务状态' "$work/fail-output"
grep -Fq '回滚未通过' "$work/broken-output"
grep -Fq '正在执行另一项' "$work/lock-output"
compgen -G "$work/broken/tmp.*/previous.service" >/dev/null
printf 'Master update transaction checks passed\n'
