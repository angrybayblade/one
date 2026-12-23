package installer

import _ "embed"

//go:embed prepare.sh
var Prepare []byte

//go:embed install.sh
var Install []byte

//go:embed ssh-gateway.sh
var SSHGateway []byte

//go:embed setup-firewall.sh
var SetupFirewall []byte

//go:embed incus-firewall.sh
var IncusFirewall []byte

//go:embed linuxvm/driver.py
var LinuxVM []byte

//go:embed egress-guest.py
var GuestEgress []byte

//go:embed install-macos.sh
var InstallDarwin []byte

//go:embed update.sh
var Update []byte

//go:embed cli.sh
var CLI []byte
