#!/bin/sh
set -eu
# Scope rules to One's bridge. Do not replace unrelated firewall tables.
cat > /etc/one/firewall.nft <<'NFT'
table inet one {
    set non_internet_v4 {
        type ipv4_addr
        flags interval
        elements = { 0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8,
                     169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.0.2.0/24,
                     192.168.0.0/16, 198.18.0.0/15, 198.51.100.0/24, 203.0.113.0/24,
                     224.0.0.0/4, 240.0.0.0/4 }
    }
    include "/etc/one/provider-chains.nft"
    chain host_input {
        type filter hook input priority -5; policy accept;
        include "/etc/one/provider-input.nft"
        # Never expose Caddy's administration API to guests or external hosts.
        iifname != "lo" tcp dport { 2019, 7080, 7081 } drop
    }
}
NFT
cat > /etc/one/firewall.sh <<'SH'
#!/bin/sh
set -eu
if nft list table inet one >/dev/null 2>&1; then
  { printf 'delete table inet one\n'; cat /etc/one/firewall.nft; } | nft -f -
else
  nft -f /etc/one/firewall.nft
fi
SH
chmod 700 /etc/one/firewall.sh
cat > /etc/systemd/system/one-firewall.service <<'UNIT'
[Unit]
Description=One guest and management isolation
After=network-pre.target
Before=one.service
[Service]
Type=oneshot
ExecStart=/etc/one/firewall.sh
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
UNIT
