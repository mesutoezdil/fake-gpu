#!/bin/sh
# Point the "sys" volume of a rendered manifest at the mock sysfs.
#
#   helm template ... | deploy/dra/sys-remap.sh | kubectl apply -f -
#
# MOCK_SYS is the mock's sysfs on the node. Fails if there is no such volume,
# because the driver would then read the node's real /sys.
exec awk -v mock="${MOCK_SYS:-/var/lib/fake-gpu/sys}" '
    # Lines expected in order: the volume name, "hostPath:", "path: /sys".
    { text = $0; gsub(/["\047]/, "", text); gsub(/^ +| +$/, "", text) }
    text == "- name: sys"                  { next_is = "hostPath:"; print; next }
    next_is != "" && text == next_is {
        if (text == "hostPath:") { next_is = "path: /sys"; print; next }
        $0 = substr($0, 1, index($0, "path:") - 1) "path: " mock
        found = 1
    }
    { next_is = ""; print }
    END {
        if (!found) { print "sys-remap: no \"sys\" hostPath volume found" > "/dev/stderr"; exit 1 }
    }'
