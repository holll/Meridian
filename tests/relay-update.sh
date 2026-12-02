#!/usr/bin/env bash
# Exercise the real Relay CLI readiness gate and rollback against a fake unit.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
repo="$PWD"
work=$(mktemp -d /tmp/meridian-relay-update.XXXXXXXX)
[[ "$(realpath -- "$work")" == "$work" && "$work" == /tmp/meridian-relay-update.* ]]
trap 'rm -rf -- "$work"' EXIT

fixture_binary() {
    printf '#!/bin/bash\nprintf "%%s\\n" %q\n' "$2" > "$1"
    chmod 0755 "$1"
}

exercise() (
    set -e
    local dir="$1" initial="$2" behavior="$3"
    # shellcheck source=../install-relay.sh
    source "$repo/install-relay.sh"
    export TMPDIR="$dir"
    INSTALL_DIR="$dir/bin"
    DATA_DIR="$dir/data"
    SERVICE_FILE="$dir/relay.service"
    PREVIOUS_BIN="$INSTALL_DIR/$BIN_NAME.previous"
    mkdir -p -- "$INSTALL_DIR" "$DATA_DIR"
    printf 'original unit\n' > "$SERVICE_FILE"
    printf '%s\n' 'PORT="9510"' 'PANEL_BIND_ADDR=0.0.0.0' > "$DATA_DIR/.env"
    printf '%s\n' "$initial" > "$dir/active"
    fixture_binary "$INSTALL_DIR/$BIN_NAME" v2.8.4
    init_privilege() { :; }
    is_systemd() { return 0; }
    service_is_active() { [[ $(<"$dir/active") == 1 ]]; }
    # The test fixtures are intentionally under /tmp and not owned by root in CI.
    root_managed_path() { [[ "$behavior" != untrusted || "$1" != "$INSTALL_DIR" ]]; }
    legacy_installer_unit() { return 0; }
    write_systemd_service() {
        printf 'new unit\n' > "$SERVICE_FILE"
        as_root systemctl daemon-reload "$SERVICE_NAME"
    }
    as_root() {
        case "$1" in
            systemctl)
                printf '%s\n' "$2" >> "$dir/events"
                case "$2" in
                    stop) printf '0\n' > "$dir/active" ;;
                    start) printf '1\n' > "$dir/active" ;;
                    restart)
                        [[ "$behavior" != restart_failure ]] || return 1
                        printf '1\n' > "$dir/active"
                        ;;
                    daemon-reload) : ;;
                    *) return 1 ;;
                esac ;;
            stat) printf '0\n' ;;
            install) cp -- "${@: -2:1}" "${@: -1}" && chmod 0755 "${@: -1}" ;;
            *) "$@" ;;
        esac
    }
    resolve_latest_version() { printf 'v2.9.0\n'; }
    download_release_binary() {
        DOWNLOADED_BINARY="$2/download"
        fixture_binary "$DOWNLOADED_BINARY" "$1"
    }
    sleep() { :; }
    curl() {
        [[ "${*: -1}" == 'http://127.0.0.1:9510/healthz' ]] || return 1
        service_is_active || return 1
        if [[ $(get_current_version) == v2.8.4 && "$behavior" == legacy ]]; then
            printf '%s\n\n200' '{"status":"ok","last_sync":1820000000}'
        elif [[ $(get_current_version) == v2.8.4 || "$behavior" == ready ]]; then
            printf '%s\n\n200' '{"last_config":1820000000,"ready":true,"status":"ok","last_heartbeat":0,"last_sync":1820000000}'
        elif [[ "$behavior" == malformed ]]; then
            printf '%s\n\n200' '{"status":"ok"}'
        else
            printf '%s\n\n503' '{"ready":false,"status":"sync_failed","last_sync":1820000000,"last_config":0,"last_heartbeat":1820000000,"config_error":"master_http_401"}'
        fi
    }
    if [[ "$behavior" == locked ]]; then
        lock_install_directory
    fi
    do_update
)

run_case() {
    local name="$1" active="$2" outcome="$3" expected="$4" actual
    # A subshell started outside a condition retains set -e inside the updater.
    set +e
    exercise "$work/$name" "$active" "$outcome" > "$work/$name-output" 2>&1 &
    wait "$!"
    actual=$?
    set -e
    if [[ "$actual" != "$expected" ]]; then
        printf '%s: exit=%s want=%s\n%s\n' "$name" "$actual" "$expected" "$(<"$work/$name-output")" >&2
        exit 1
    fi
}
run_case active 1 ready 0
run_case stopped 0 ready 0
run_case unready 1 heartbeat_only 1
run_case malformed 1 malformed 1
run_case restart 1 restart_failure 1
run_case legacy 1 legacy 1
run_case locked 1 locked 1
run_case untrusted 1 untrusted 1
for name in active stopped; do
    [[ $("$work/$name/bin/meridian-relay" --version) == v2.9.0 ]]
    [[ $("$work/$name/bin/meridian-relay.previous" --version) == v2.8.4 ]]
    [[ $(<"$work/$name/relay.service") == 'new unit' ]]
done
[[ $(<"$work/active/active") == 1 && $(<"$work/stopped/active") == 0 ]]
for name in unready malformed restart legacy locked untrusted; do
    [[ $("$work/$name/bin/meridian-relay" --version) == v2.8.4 ]]
    [[ $(<"$work/$name/relay.service") == 'original unit' && $(<"$work/$name/active") == 1 ]]
    [[ ! -e "$work/$name/bin/meridian-relay.previous" ]]
done
[[ ! -e "$work/locked/events" && ! -e "$work/untrusted/events" ]]
grep -Fq 'master_http_401' "$work/unready-output"
grep -Fq '旧版本未提供已就绪证明' "$work/legacy-output"
printf 'Relay readiness and update transaction checks passed\n'
