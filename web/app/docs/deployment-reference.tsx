import Link from "next/link";
import { Commands, hostLoginCheck, readToken, type Guide } from "./guide";

const zoneSetup = "https://developers.cloudflare.com/dns/zone-setups/full-setup/setup/";
const tokenSetup = "https://developers.cloudflare.com/fundamentals/api/get-started/create-token/";

const cloudflare: Guide = {
  slug: "cloudflare",
  title: "Domains and Cloudflare tokens",
  description: "Choose a name for your fleet, authorize DNS changes and check what One creates.",
  resume: { href: "/docs/self-host/dns/", label: "Return to DNS setup" },
  steps: [
    {
      slug: "", title: "Choose a domain and activate its zone",
      content: <>
        <h3>Choose the names people will use</h3>
        <p>A registrar is where you bought your domain. A DNS provider publishes the records that tell browsers which IP to contact. You can keep your registrar and use Cloudflare, the DNS provider included with One.</p>
        <p>Run <code>one providers dns</code> on your workstation to see which adapters your build includes and which credential each expects. The installer selects Cloudflare by default. In a build with another adapter, select it with <code>--dns NAME</code> on the first <code>one up --host</code> command.</p>
        <p>If you own <code>example.com</code>, you can give One the suffix <code>vm.example.com</code>. The dashboard becomes <code>one.vm.example.com</code> and a VM named <code>sandbox</code> gets <code>sandbox.vm.example.com</code>. To use names like <code>sandbox.one.xyz</code>, supply <code>--domain one.xyz</code> for the domain you own.</p>
        <h3>Make Cloudflare authoritative</h3>
        <ol>
          <li>Open your domain in the Cloudflare dashboard. If it already shows <strong>Active</strong>, continue to the token guide.</li>
          <li>For a new zone, add the registered domain (such as <code>example.com</code>) to Cloudflare. Review imported records for existing websites and mail before changing nameservers.</li>
          <li>Follow Cloudflare’s full setup for your registrar, including its DNSSEC instructions if your domain is signed. At the registrar, use the nameservers Cloudflare assigned. Wait for <strong>Active</strong>. <a href={zoneSetup}>Cloudflare domain setup</a></li>
        </ol>
        <p>One finds the active parent zone for your suffix. An unused subdomain lets an existing website keep its records. The installer creates the dashboard and wildcard A records itself.</p>
      </>,
      expect: "Cloudflare shows Active for the zone, and you know the suffix you will pass to --domain.",
      trouble: <>If the domain stays pending, compare the nameservers at the registrar with the pair assigned to this zone. If another service already uses a hostname under your intended suffix, choose an unused suffix or review those records before installing.</>,
    },
    {
      slug: "token", title: "Create a scoped API token",
      content: <>
        <p>The token lets the installed host manage records even when your workstation is offline. Use a Cloudflare user with permission to manage DNS for the chosen zone. <a href="https://dash.cloudflare.com/profile/api-tokens">Open API Tokens in Cloudflare</a></p>
        <ol>
          <li>Choose <strong>Create Token</strong> and start a custom token. Give it a recognizable name such as <code>one-fleet-dns</code>.</li>
          <li>Add a zone policy. For permissions, select <strong>Zone → Zone → Read</strong> so One can locate the zone, and <strong>Zone → DNS → Edit</strong> so it can list and create DNS records.</li>
          <li>Under zone resources, include only the specific zone you activated. For a suffix of <code>vm.example.com</code>, that is normally <code>example.com</code>.</li>
          <li>Review the summary, create the token and save the value in your password manager when Cloudflare displays it. For other dashboard layouts, see <a href={tokenSetup}>Cloudflare’s API token guide</a>.</li>
        </ol>
        <p>Back in your workstation terminal, run the line below, paste the saved value at the hidden prompt, and press Enter. <code>export</code> makes it available to the installer launched from this shell.</p>
        <Commands where="Workstation · Bash or zsh">{readToken}</Commands>
        <p><code>CLOUDFLARE_API_TOKEN</code> holds the scoped token. One does not accept a Global API Key, a zone ID or a One dashboard password in that variable.</p>
      </>,
      expect: "The Cloudflare token summary names exactly your zone and both permissions. The terminal returns to its prompt after the paste.",
      trouble: <>If the variable disappears, load it again in the terminal that will run the install. If you enabled IP filtering on the token, include the Linux host that will make DNS requests.</>,
    },
    {
      slug: "verify", title: "Verify the token and DNS records",
      content: <>
        <h3>Before installation</h3>
        <p>Test that child processes in your current shell receive a nonempty value. This prints only the check result.</p>
        <Commands where="Workstation">{'sh -c \'if [ -n "$CLOUDFLARE_API_TOKEN" ]; then echo "Token is set"; else echo "Token is missing"; fi\''}</Commands>
        <p>For a read-only permissions check, replace <code>example.com</code> with the zone in the dashboard. This command passes the authorization header on standard input. The response should contain <code>"success":true</code> and the matching zone with <code>"status":"active"</code>.</p>
        <Commands where="Workstation · requires curl">{`printf 'Authorization: Bearer %s\\n' "$CLOUDFLARE_API_TOKEN" | curl -sS --header @- 'https://api.cloudflare.com/client/v4/zones?name=example.com'`}</Commands>
        <p>An empty result means this token cannot see a zone with that name. Confirm DNS Edit on the token summary separately. If the token is limited to the server’s IP, perform the zone check via the Cloudflare dashboard and let the installer test access from the server.</p>
        <h3>After installation</h3>
        <p>In Cloudflare’s DNS records, look for two <strong>DNS only</strong> A records. With our example suffix they are <code>one.vm.example.com</code> and <code>*.vm.example.com</code>, both pointing to your server’s public IPv4. The wildcard covers new machine names. Caddy on the host provides HTTPS.</p>
        <p>One stores the DNS token in <code>/etc/one/cloudflare.token</code> on the host with owner-only read/write access and periodically checks the records. After setup you can run <code>unset CLOUDFLARE_API_TOKEN</code> on the workstation. Keep the server’s token valid for reconciliation.</p>
      </>,
      expect: "Before installation, the token can see the active zone. After installation, both DNS-only records point to the host.",
      trouble: <>“DNS conflict” means another record at one of those names differs in type, address or proxy status. Inspect it in Cloudflare. Choose a free suffix if that record serves another application. A matching DNS record followed by an HTTPS timeout points to the <Link href="/docs/networking/https/">gateway checks</Link>.</>,
    },
  ],
};

const providers: Guide = {
  slug: "providers",
  title: "VM runtimes",
  description: "One uses one runtime per host. Choose it on the first install. Every bundled runtime uses the same fleet CLI, app URLs and owner login.",
  resume: { href: "/docs/self-host/install/", label: "Return to the install command" },
  steps: [
    {
      slug: "", title: "Incus · default",
      content: <>
        <p>A hosting provider such as Hetzner supplies the physical server. A VM runtime is the software on that server that starts guests and manages their disks. KVM gives the runtime access to the processor’s virtualization features.</p>
        <h3>When to use Incus</h3>
        <p>Use the default for a first fleet. Incus manages Linux guests, their persistent storage and a private network bridge. One creates full KVM virtual machines with a Debian cloud image and configures the guest’s SSH account at first boot.</p>
        <p>Leave the provider flag out of <Link href="/docs/self-host/install/">the install command</Link>. One installs the packages and prepares the <code>metal-fleet</code> storage pool and profile and the <code>mfbr0</code> bridge. You do not need to run Incus initialization yourself.</p>
        <h3>Check the installed runtime</h3>
        <Commands where="Linux host · after installation">{'systemctl is-active incus\nsudo incus --force-local list'}</Commands>
        <p>Choose <Link href="/docs/providers/firecracker/">Firecracker</Link> for One’s microVM configuration or <Link href="/docs/providers/qemu/">QEMU</Link> to run its KVM-backed emulator directly. The installed fleet records its provider. Changing a flag later does not migrate existing disks.</p>
      </>,
      expect: "With the default installation, Settings shows Incus / KVM and the Incus list includes the VM you created.",
      trouble: <>If the installer reports KVM unavailable, check <code>ls -l /dev/kvm</code> on the Linux host. On a rented VM, ask the host provider whether nested KVM is exposed. On Ubuntu, check that APT can find the Incus package in universe.</>,
    },
    {
      slug: "firecracker", title: "Firecracker microVMs",
      content: <>
        <p>Firecracker runs a Linux microVM with a small set of virtual devices. One launches it through its jailer, which isolates the runtime process on the host. Each guest gets a persistent disk and a private network interface.</p>
        <p>On the Linux host, check for both device files below. KVM runs the VM. TUN/TAP lets One connect the guest’s virtual network interface to the host.</p>
        <Commands where="Linux host · before installation">{'ls -l /dev/kvm /dev/net/tun'}</Commands>
        <p>On your workstation, add <code>--provider firecracker</code> to the <Link href="/docs/self-host/install/">first install command</Link>. One installs the pinned Firecracker runtime, prepares the Ubuntu guest image and manages each VM as a systemd service.</p>
        <Commands where="Linux host · after creating sandbox">{'systemctl status one-firecracker@sandbox --no-pager'}</Commands>
        <p>To try this runtime on a compatible Mac first, use <Link href="/docs/firecracker/">the local Firecracker guide</Link>. That setup runs a Linux host inside Lima and uses local HTTP.</p>
      </>,
      expect: "Settings identifies Firecracker and the sandbox service is active while the machine is running.",
      trouble: <>For a guest boot failure, look at <code>sudo journalctl -u one-firecracker@sandbox -b</code> on the Linux host. The first installation needs access to the runtime and guest image downloads.</>,
    },
    {
      slug: "qemu", title: "QEMU with KVM",
      content: <>
        <p>Choose this runtime if you want One to start QEMU directly. QEMU supplies the virtual machine and its devices. KVM accelerates guest execution. One prepares the Ubuntu guest disk, networking and the systemd service for each VM.</p>
        <p>Check the host devices, then add <code>--provider qemu</code> to the <Link href="/docs/self-host/install/">first install command</Link>. This driver requires hardware virtualization even though QEMU also supports software emulation elsewhere.</p>
        <Commands where="Linux host · before installation">{'ls -l /dev/kvm /dev/net/tun'}</Commands>
        <Commands where="Linux host · after creating sandbox">{'systemctl status one-qemu@sandbox --no-pager'}</Commands>
        <p>For both QEMU and Firecracker, One prepares a kernel on the host and boots guests from it. Their persistent guest disks and runtime state live under <code>/var/lib/one-vmm</code>. Include these with the fleet database in your backup plan.</p>
      </>,
      expect: "Settings identifies QEMU and the sandbox service is active while the VM is running.",
      trouble: <>Read <code>sudo journalctl -u one-qemu@sandbox -b</code> for startup errors. Use <code>one providers</code> on the workstation to list driver names before installing.</>,
    },
  ],
};

const networking: Guide = {
  slug: "networking",
  title: "Host and guest networking",
  description: "Check which connections reach your server, how the gateway serves apps and how guests reach the internet.",
  resume: { href: "/docs/self-host/", label: "Return to host setup" },
  steps: [
    {
      slug: "", title: "Check host access and firewall rules",
      content: <>
        <h3>Test the installer’s SSH access</h3>
        <p>Replace the sample login below with the one for your server. If this is your first connection, use your provider’s web or serial console to run <code>ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code>. Compare its fingerprint with the ED25519 fingerprint in the first interactive SSH prompt.</p>
        <Commands where="Workstation · after accepting the host key">{hostLoginCheck}</Commands>
        <p>The result should be <code>0</code> without a password prompt. If you use an SSH alias or a custom SSH port, keep the login, port and key in your workstation’s SSH config. Add <code>--public-ip</code> and the host’s assigned IPv4 to the install command if the alias cannot resolve to a single address.</p>
        <h3>Set the provider firewall</h3>
        <p>Use the firewall or security group attached to the server in your hosting account. Add these inbound TCP rules alongside any existing rules you need. On a dedicated Hetzner server, the firewall is in Robot. <a href="https://docs.hetzner.com/robot/dedicated-server/firewall/">Hetzner Robot firewall guide</a></p>
        <ul>
          <li><strong>Host SSH</strong> (usually 22) from your administrator IPs. One uses the same login for installation.</li>
          <li><strong>80 and 443</strong> from the internet. Browsers and public certificate authorities must reach Caddy, the web server on the host. One still checks owner access for private apps.</li>
          <li><strong>2201–2299</strong> from clients that need guest SSH. One assigns each VM a port from this range. The dashboard and guest web apps share HTTPS port 443.</li>
        </ul>
        <p>If outbound traffic is filtered, allow DNS to the host’s resolvers and access to the package repositories, image downloads, Cloudflare API and certificate authority. A stateless provider firewall also needs return traffic rules. Keep controller ports 7080 and 7081 internal.</p>
        <Commands where="Linux host · before first install">{'ip -o -4 addr show scope global\nss -ltn \'( sport = :80 or sport = :443 )\''}</Commands>
      </>,
      expect: "The host owns your chosen public IPv4, the SSH check prints 0, and neither web port has a listener on a fresh host.",
      trouble: <>A public IP translated to a private host address by an upstream router fails the installer’s address check. If an existing service owns port 80 or 443, choose a different host or plan moving that service first. The installer also preserves unrelated Caddy configurations.</>,
    },
    {
      slug: "https", title: "Trace a private HTTPS app",
      content: <>
        <ol>
          <li><strong>DNS.</strong> When a browser opens <code>https://sandbox.vm.example.com</code>, the wildcard DNS record resolves the name to the host’s public IPv4.</li>
          <li><strong>TLS.</strong> Caddy receives the connection on port 443. It asks One whether the hostname is allowed, then obtains and renews the certificate for that name. Cloudflare provides DNS. The host terminates TLS.</li>
          <li><strong>App routing.</strong> One checks the app’s visibility and owner session, then forwards allowed HTTP traffic to the guest’s private address and configured port. A fresh VM has a welcome service on port 18080.</li>
        </ol>
        <p>To serve another app, make it listen on the guest network interface, then change its port in <strong>Machines → your machine → Access</strong>. The example application guide includes the guest and workstation commands. <Link href="/docs/machines/app/">Serve your own app</Link></p>
        <h3>Find where a request stops</h3>
        <p>Replace the two example hostnames with yours. With <code>dig</code> available, both lookups should return the server IP. Open the dashboard URL in your browser to check that its certificate is trusted.</p>
        <Commands where="Workstation · after install">{'dig +short A one.vm.example.com\ndig +short A sandbox.vm.example.com'}</Commands>
        <Commands where="Linux host · gateway status">{'systemctl is-active one one-firewall caddy\nsudo journalctl -u caddy -u one -b -n 30 --no-pager'}</Commands>
      </>,
      expect: "Both names resolve to the host, the services are active, and signing in as the owner opens the private app over HTTPS.",
      trouble: <>A missing or wrong address points to <Link href="/docs/cloudflare/verify/">DNS records</Link>. A connection timeout with correct DNS points to firewall or service reachability. A gateway error after sign-in points to the guest process, its bind address or its saved port.</>,
    },
    {
      slug: "egress", title: "Understand guest outbound access",
      content: <>
        <p>When a guest connects to an internet service, its runtime routes traffic through the Linux host. Address translation (NAT) lets guests with private IPv4 addresses share the host’s public address. Incus sets up a bridge. Firecracker and QEMU use per-guest TAP interfaces, which work like virtual network cables.</p>
        <p>To test ordinary outbound access, run the following inside a real VM. The first command checks name resolution. The second checks an HTTPS connection to the same public site.</p>
        <Commands where="Guest shell">{'getent ahostsv4 example.com\ncurl -I --max-time 10 https://example.com'}</Commands>
        <p>App visibility controls incoming browser requests. Outbound API credentials are configured separately. For a granted API hostname, One directs requests through a private gateway that can exchange the guest placeholder for the stored token. Other destinations use the ordinary outbound route. <Link href="/docs/credentials/">Set up an outbound credential</Link></p>
      </>,
      expect: "The guest resolves an IPv4 address and receives an HTTP response over TLS.",
      trouble: <>If name resolution fails, check the guest’s resolver and the host’s outbound DNS policy. If lookup succeeds but HTTPS times out, check outbound TCP 443 and the host’s forwarding rules. A 401 from a credentialed API calls for checking the <Link href="/docs/credentials/grant/">machine grant</Link>.</>,
    },
  ],
};

export const references = [cloudflare, providers, networking];
