#!/bin/sh
set -eu
if command -v ufw >/dev/null && ufw status | grep -q 'Status: active'; then
    ufw allow 2201:2299/tcp comment "One guest SSH"
    ufw allow in on mfbr0 to any port 53 comment "One guest DNS"
    ufw allow in on mfbr0 proto udp to any port 67 comment "One guest DHCP"
    ufw route allow in on mfbr0 comment "One guest egress"
    ufw route allow out on mfbr0 proto tcp to any port 22 comment "One guest SSH forwarding"
fi
cat > /etc/one/provider-input.nft <<'NFT'
        # Permit responses to host-initiated connections to guest apps.
        iifname "mfbr0" ct direction reply ct state established accept
        iifname "mfbr0" udp dport { 53, 67 } accept
        iifname "mfbr0" tcp dport 53 accept
        iifname "mfbr0" drop
NFT
mkdir -p /etc/systemd/system/one.service.d
printf '[Unit]\nAfter=incus.service\n' > /etc/systemd/system/one.service.d/provider.conf
