#!/bin/sh
set -eu
umask 077
state=/var/lib/infestation/api-service
runtime=/run/infestation-api-service
service=svc:k8s-api
install -d -m 0700 "$state" "$runtime"

# Serialize Serve changes and maintenance intent, including direct operator calls.
lock() {
    exec 9>"$runtime/lock"
    flock -w 20 9
}
unlock() {
    exec 9>&-
}
serve() {
    timeout -k 2s 5s /usr/bin/tailscale serve "$@" >/dev/null 2>&1
}
withdraw() {
    if ! serve drain "$service"; then
        echo "Private Kubernetes API withdrawal failed" >&2
        return 1
    fi
}
ready() {
    timeout -k 2s 5s /usr/local/bin/k3s kubectl \
        --kubeconfig=/etc/rancher/k3s/k3s.yaml \
        --server=https://127.0.0.1:6443 --request-timeout=4s \
        get --raw=/readyz >/dev/null 2>&1
}

case "${1:-}" in
    hold)
        lock
        : >"$state/maintenance"
        withdraw
        ;;
    resume)
        lock
        # Reset stability even if hold and resume occurred between two polls.
        : >"$runtime/recheck"
        rm -f "$state/maintenance"
        ;;
    withdraw)
        lock
        withdraw
        ;;
    monitor)
        lock
        # A prior boot may have left an advertisement in Tailscale preferences.
        withdraw
        unlock

        successes=0
        advertised=0
        while true; do
            lock
            if [ -e "$runtime/recheck" ]; then
                rm -f "$runtime/recheck"
                successes=0
                advertised=0
            fi
            if [ -e "$state/maintenance" ] || ! ready; then
                successes=0
                if withdraw && [ "$advertised" = 1 ]; then
                    echo "Private Kubernetes API withdrawn"
                    advertised=0
                fi
            else
                if [ "$successes" -lt 3 ]; then
                    successes=$((successes + 1))
                fi
                if [ "$successes" = 3 ]; then
                    if [ "$advertised" = 0 ] && ! serve --yes "--service=$service" --tcp=443 tcp://127.0.0.1:6443; then
                        # The configure command may have already added the advertisement.
                        withdraw || true
                        echo "Private Kubernetes API forwarding configuration failed" >&2
                    elif serve advertise "$service"; then
                        if [ "$advertised" = 0 ]; then
                            echo "Private Kubernetes API advertised"
                            advertised=1
                        fi
                    else
                        withdraw || true
                        advertised=0
                        echo "Private Kubernetes API advertisement failed" >&2
                    fi
                fi
            fi
            unlock
            sleep 5
        done
        ;;
    *)
        echo "Usage: api-service {monitor|hold|resume|withdraw}" >&2
        exit 2
        ;;
esac
