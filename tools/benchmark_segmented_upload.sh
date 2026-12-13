#!/usr/bin/env bash
# Run a compiled Linux telegram test binary in a network namespace.
set -euo pipefail
binary=$(realpath "${1:?pass the telegram test binary}")
[[ -x "$binary" ]] || exit 2
export TMPDIR="${TMPDIR:-/var/tmp}"
[[ $(df -Pk "$TMPDIR" | awk 'END {print $4}') -ge 5242880 ]] || { echo "Need 5 GiB of temporary disk" >&2; exit 2; }
unset HTTP_PROXY HTTPS_PROXY ALL_PROXY http_proxy https_proxy all_proxy
export GOTORELAY_TEST_2G=1
peak=0
samples=0
rss=0
sample() {
    local key n unit total available
    while read -r key n unit; do
        case "$key" in
            MemTotal:) total=$n ;;
            MemAvailable:) available=$n; break ;;
        esac
    done < /proc/meminfo
    local used=$(( (total-available)*1024 ))
    if (( used>peak )); then peak=$used; fi
    samples=$(( samples+1 ))
}
"$binary" -test.list='^TestOfflineSegmentedTwoGiBRecordingAndLostPublishReceipt$' | grep -Fxq TestOfflineSegmentedTwoGiBRecordingAndLostPublishReceipt
sample
baseline=$peak
unshare -n -- "$binary" -test.run='^TestOfflineSegmentedTwoGiBRecordingAndLostPublishReceipt$' -test.v -test.count=1 -test.timeout=6m &
pid=$!
while kill -0 "$pid" 2>/dev/null; do
    sample
    if [[ -r /proc/$pid/status ]]; then
        while read -r key n unit; do
            if [[ $key == VmHWM: ]]; then
                if (( n>rss )); then rss=$n; fi
                break
            fi
        done < /proc/$pid/status || true
    fi
    sleep 0.02
done
status=0
wait "$pid" || status=$?
sample
printf 'host_baseline_bytes=%d host_sampled_peak_bytes=%d samples=%d test_vmHWM_KiB=%d test_exit=%d\n' "$baseline" "$peak" "$samples" "$rss" "$status"
(( status==0 && samples>2 && rss>0 )) || exit 1
(( peak<=650000000 )) || exit 3
