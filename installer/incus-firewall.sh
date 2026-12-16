#!/bin/sh
set -eu
if command -v ufw >/dev/null && ufw status | grep -q 'Status: active'; then
    if [ "${ONE_SSH_MODE:-direct}" != tunnel ]; then
        ufw allow 2201:2299/tcp comment "One guest SSH"
        ufw route allow out on mfbr0 proto tcp to any port 22 comment "One guest SSH forwarding"
    fi
    ufw allow in on mfbr0 proto tcp to any port 7443 comment "One credential egress"
    ufw allow in on mfbr0 to any port 53 comment "One guest DNS"
    ufw allow in on mfbr0 proto udp to any port 67 comment "One guest DHCP"
    ufw route allow in on mfbr0 comment "One guest egress"
fi
cat > /etc/one/provider-input.nft <<'NFT'
        # Permit responses to host-initiated connections to guest apps.
        iifname "mfbr0" ct direction reply ct state established accept
        iifname "mfbr0" udp dport { 53, 67 } accept
        iifname "mfbr0" tcp dport 53 accept
        iifname "mfbr0" ct status dnat tcp dport 7443 accept
        iifname "mfbr0" drop
NFT
# br_netfilter can pass bridged IPv4 through the inet forward hook. Limit
# the peer exception to packets staying on mfbr0 within a connected prefix.
bridge_peer_rules=$(ip -4 route show dev mfbr0 proto kernel scope link |
    awk '$1 ~ /^[0-9.]+(\/[0-9]+)?$/ {
        printf "        iifname \"mfbr0\" oifname \"mfbr0\" ip saddr %s ip daddr %s accept\n", $1, $1
    }')
cat > /etc/one/provider-chains.nft <<NFT
    chain vm_forward {
        type filter hook forward priority -5; policy accept;
        iifname "mfbr0" ct direction reply ct state established,related accept
$bridge_peer_rules
        iifname "mfbr0" ip daddr @non_internet_v4 drop
        iifname "mfbr0" meta nfproto ipv6 drop
    }
    chain vm_egress_in {
        type nat hook prerouting priority dstnat; policy accept;
        iifname "mfbr0" ip daddr 192.0.2.1 tcp dport 443 redirect to :7443
    }
NFT
mkdir -p /etc/systemd/system/one.service.d
printf '[Unit]\nAfter=incus.service\n' > /etc/systemd/system/one.service.d/provider.conf
