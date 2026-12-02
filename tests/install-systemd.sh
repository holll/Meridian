#!/usr/bin/env bash
# Exercise the real unit renderers without installing services or accounts.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
repo="$PWD"
work=$(mktemp -d /tmp/meridian-unit-test.XXXXXXXX)
[[ "$work" == /tmp/meridian-unit-test.* ]]
trap '[[ "$work" == /tmp/meridian-unit-test.* ]] && rm -rf -- "$work"' EXIT

assert_line() { grep -Fxq -- "$2" "$1" || { printf 'Missing %s in %s\n' "$2" "$1" >&2; return 1; }; }

(
    # shellcheck source=../install.sh
    source "$repo/install.sh"
    SERVICE_FILE="$work/meridian.service"
    INSTALL_DIR="$work/bin"
    DATA_DIR="$work/master"
    is_systemd() { return 0; }
    as_root() {
        case "$1" in
            install) cp -- "${@: -2:1}" "${@: -1}" ;;
            mktemp|mv|rm) "$@" ;;
            systemctl) : ;;
            *) return 1 ;;
        esac
    }
    mkdir -- "$work/master-stage"
    write_systemd_service "$work/master-stage"
    assert_line "$SERVICE_FILE" 'User=meridian'
    assert_line "$SERVICE_FILE" 'Group=meridian'
    assert_line "$SERVICE_FILE" 'ProtectSystem=strict'
    assert_line "$SERVICE_FILE" "ReadWritePaths=$DATA_DIR"
    assert_line "$SERVICE_FILE" 'CapabilityBoundingSet='
)
(
    # shellcheck source=../install-relay.sh
    source "$repo/install-relay.sh"
    SERVICE_FILE="$work/meridian-relay.service"
    INSTALL_DIR="$work/relay"
    DATA_DIR="$INSTALL_DIR"
    mkdir -- "$DATA_DIR"
    : > "$DATA_DIR/.env"
    is_systemd() { return 0; }
    ensure_service_account() { :; }
    as_root() {
        case "$1" in
            install) cp -- "${@: -2:1}" "${@: -1}" ;;
            stat) printf '0\n' ;;
            test) "$@" ;;
            chmod|chown|systemctl) : ;;
            *) return 1 ;;
        esac
    }
    write_systemd_service
    assert_line "$SERVICE_FILE" 'User=meridian-relay'
    assert_line "$SERVICE_FILE" 'Group=meridian-relay'
    assert_line "$SERVICE_FILE" 'ProtectSystem=strict'
    assert_line "$SERVICE_FILE" 'CapabilityBoundingSet='
    if grep -q '^ReadWritePaths=' "$SERVICE_FILE"; then
        printf 'Relay must not have writable installation or configuration paths\n' >&2
        exit 1
    fi
)
printf 'Installer unit regression checks passed\n'
