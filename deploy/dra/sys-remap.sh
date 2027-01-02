#!/bin/sh
# Point the "sys" volume of a rendered manifest at the mock sysfs.
#
#   helm template ... --namespace amd-gpu-dra | deploy/dra/sys-remap.sh | kubectl apply -f -
#
# MOCK_SYS is the mock's sysfs on the node. Fails if there is no such volume,
# because the driver would then read the node's real /sys.
#
# HAMi's amd-dra-driver brings its own libamd_smi, which finds no real card and
# so publishes no uuid. Set MOCK_SMI_AT to the library's path in the driver's
# image (/usr/lib64/libamd_smi.so.27) to mount the mock over it, with the card
# state it reads. MOCK_SMI is the mock's copy on the node, staged by the agent
# next to the sysfs.
exec awk -v mock="${MOCK_SYS:-/var/lib/fake-gpu/sys}" -v smi_at="${MOCK_SMI_AT:-}" -v smi="${MOCK_SMI:-}" '
    BEGIN {
        root = mock; sub(/\/sys$/, "", root)
        if (smi == "") smi = root "/driver/usr/lib64/libamd_smi.so"
    }
    # Lines expected in order: the volume name, "hostPath:", "path: /sys".
    { lines[NR] = $0; text = $0; gsub(/["\047]/, "", text); gsub(/^ +| +$/, "", text) }
    text == "- name: sys"                  { next_is = "hostPath:"; indent = substr($0, 1, index($0, "-") - 1); next }
    next_is != "" && text == next_is {
        if (text == "hostPath:") { next_is = "path: /sys"; next }
        lines[NR] = substr($0, 1, index($0, "path:") - 1) "path: " mock
        found = 1
        if (smi_at != "")
            extra[NR] = indent "- name: mock-amd-smi\n" indent "  hostPath:\n" indent "    path: " smi "\n" indent "    type: File\n" \
                        indent "- name: mock-smi-state\n" indent "  hostPath:\n" indent "    path: " root "/smi"
    }
    next_is == "hostPath:" && text == "mountPath: /sys" && smi_at != "" {
        extra[NR] = indent "- name: mock-amd-smi\n" indent "  mountPath: " smi_at "\n" indent "  readOnly: true\n" \
                    indent "- name: mock-smi-state\n" indent "  mountPath: /var/lib/fake-gpu/smi\n" indent "  readOnly: true"
    }
    { next_is = "" }
    END {
        if (!found) { print "sys-remap: no \"sys\" hostPath volume found" > "/dev/stderr"; exit 1 }
        for (i = 1; i <= NR; i++) { print lines[i]; if (i in extra) print extra[i] }
    }'
