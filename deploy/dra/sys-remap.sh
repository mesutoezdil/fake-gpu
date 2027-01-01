#!/bin/sh
# Point the "sys" volume of a rendered manifest at the mock sysfs.
#
#   helm template ... --namespace amd-gpu-dra | deploy/dra/sys-remap.sh | kubectl apply -f -
#
# MOCK_SYS is the mock's sysfs on the node. Fails if there is no such volume,
# because the driver would then read the node's real /sys.
exec awk -v mock="${MOCK_SYS:-/var/lib/fake-gpu/sys}" '
    # Lines expected in order: the volume name, "hostPath:", "path: /sys".
    { lines[NR] = $0; text = $0; gsub(/["\047]/, "", text); gsub(/^ +| +$/, "", text) }
    text == "- name: sys"                  { next_is = "hostPath:"; next }
    next_is != "" && text == next_is {
        if (text == "hostPath:") { next_is = "path: /sys"; next }
        lines[NR] = substr($0, 1, index($0, "path:") - 1) "path: " mock
        found = 1
    }
    { next_is = "" }
    END {
        if (!found) { print "sys-remap: no \"sys\" hostPath volume found" > "/dev/stderr"; exit 1 }
        for (i = 1; i <= NR; i++) print lines[i]
    }'
