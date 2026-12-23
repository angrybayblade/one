import Link from "next/link";
import { Commands, checkout, hostLoginCheck, pathSetup, readToken, type Guide } from "./guide";

export const selfHost: Guide = {
  slug: "self-host",
  title: "Deploy on a Linux server",
  description: "Start with a server you control. Finish with a Linux VM you can SSH into and a private app you can open over HTTPS.",
  steps: [
    {
      slug: "", title: "Prepare your Linux host",
      content: <>
        <p>Your <strong>workstation</strong> is the computer you type commands on. The <strong>host</strong> is the Linux server where One will run. Your first <strong>guest</strong> will be a VM named <code>sandbox</code> on that server.</p>
        <h3>Connect to the host</h3>
        <p>Get the server’s public IPv4 address and SSH username from your hosting provider. Replace <code>root@203.0.113.10</code> below with that login. On first connection, compare the SSH fingerprint with the one from your provider’s console before accepting it. The installer will reuse that trust.</p>
        <Commands where="Workstation">{'ssh root@203.0.113.10'}</Commands>
        <h3>Check the operating system and hardware</h3>
        <Commands where="Linux host · SSH session">{'cat /etc/os-release\nuname -m\nls -l /dev/kvm\nip -o -4 addr show scope global'}</Commands>
        <p>Look for Debian 13 or Ubuntu 24.04 LTS, <code>x86_64</code> or <code>aarch64</code>, a <code>/dev/kvm</code> device, and the same public IPv4 your provider gave you. KVM is the Linux facility that runs hardware-accelerated VMs. The host needs systemd and APT. Ubuntu also needs its universe package repository.</p>
        <h3>Check the login One will use</h3>
        <p>Type <code>exit</code> to return to your workstation. Substitute the same SSH login below. One uses it to install system services, so it needs root access or a user that can run <code>sudo</code> without a password prompt.</p>
        <Commands where="Workstation · after leaving SSH">{hostLoginCheck}</Commands>
        <p>Look for <code>0</code>, the numeric ID for root. If SSH says “Permission denied”, check that this workstation’s SSH key is authorized for the login. If sudo asks for a password, use the host’s administrator login or configure unattended sudo for the installer account.</p>
        <p>Before installing, check the firewall attached to the server in your hosting account. The network guide lists the inbound ports for the dashboard, apps and guest SSH. <Link href="/docs/networking/">Host access and firewall rules</Link></p>
      </>,
      expect: "The host exposes KVM, lists the assigned public IPv4, and the workstation’s unattended SSH check prints 0.",
      trouble: <>A VPS needs nested virtualization to host guests. If the public IP is translated to a private interface upstream, this installer cannot use it. The <Link href="/docs/networking/">host checks</Link> cover SSH, address selection and port conflicts.</>,
    },
    {
      slug: "workstation", title: "Build the workstation CLI",
      content: <>
        <h3>Check your tools</h3>
        <p>On the Mac or Linux computer you will install from, Git downloads One, Make runs its build, Go 1.26+ compiles the CLI, and Node.js 24+ with npm builds the dashboard.</p>
        <Commands where="Workstation">{'git --version\nmake --version\ngo version\nnode --version\nnpm --version\ncommand -v tar shasum'}</Commands>
        <p>On macOS, <code>xcode-select --install</code> supplies Git and Make. On Debian or Ubuntu use <code>sudo apt install git make libdigest-sha-perl</code>. Choose the download for your workstation when installing <a href="https://go.dev/doc/install">Go</a> and <a href="https://nodejs.org/en/download">Node.js with npm</a>.</p>
        <h3>Build One</h3>
        <p>Start in the directory where you keep projects. If you already have the checkout, open the <code>one</code> directory containing the Makefile and start at <code>make release</code>.</p>
        <Commands where="Workstation">{checkout + "\nmake release\n" + pathSetup + "\none version"}</Commands>
        <p>Make also uses <code>tar</code> to package the release and <code>shasum</code> to generate its checksums. The build puts the native CLI in <code>~/.local/bin</code> and Linux server bundles in <code>dist/</code>. Keep this terminal in the checkout for the next two steps.</p>
      </>,
      expect: "one version prints the CLI version, and dist/ contains one-linux-amd64 and one-linux-arm64.",
      trouble: <>If your shell cannot find One, use <code>./dist/one version</code> from the checkout. You can use <code>./dist/one</code> in place of <code>one</code> in the remaining commands.</>,
    },
    {
      slug: "dns", title: "Authorize DNS for your domain",
      content: <>
        <p>Choose the end of every machine’s hostname. For example, if you own <code>example.com</code>, using <code>vm.example.com</code> gives you <code>one.vm.example.com</code> for the dashboard and <code>sandbox.vm.example.com</code> for the guest.</p>
        <ol>
          <li>Open the domain in Cloudflare and check that its status is <strong>Active</strong>. A zone is the domain whose DNS records Cloudflare manages. <Link href="/docs/cloudflare/">Set up a zone and choose a suffix</Link></li>
          <li>Create a Cloudflare API token limited to that zone with <strong>Zone Read</strong> and <strong>DNS Edit</strong>. One uses it to find the zone and create the dashboard and wildcard records. <Link href="/docs/cloudflare/token/">Create the scoped token</Link></li>
          <li>If you haven’t loaded the token yet, run the line below in the same workstation terminal as the build. At the prompt, paste the token and press Enter. Bash and zsh hide the pasted value.</li>
        </ol>
        <Commands where="Workstation · Bash or zsh">{readToken}</Commands>
        <p>The installer reads the exported variable <code>CLOUDFLARE_API_TOKEN</code>. It expects a scoped API token. The Cloudflare Global API Key and the name <code>CLOUDFLARE_API_KEY</code> are unsupported. <Link href="/docs/cloudflare/verify/">Check the token and zone</Link></p>
      </>,
      expect: "You have chosen a DNS suffix, the parent zone is Active, and this terminal has the token ready for one up.",
      trouble: <>Opening a new terminal loses the temporary export. Repeat the hidden prompt there. If the zone is inaccessible, check the token’s permission and zone selection in Cloudflare.</>,
    },
    {
      slug: "install", title: "Install and create the first VM",
      content: <>
        <p>Use the workstation terminal where you <Link href="/docs/self-host/workstation/">built One</Link> and <Link href="/docs/self-host/dns/">loaded the DNS token</Link>. Its current directory should contain the checkout’s <code>dist/</code> folder.</p>
        <h3>Fill in your two values</h3>
        <ul>
          <li><strong>Host</strong> — replace <code>root@203.0.113.10</code> with the SSH login you tested for your Linux server.</li>
          <li><strong>Domain</strong> — replace <code>vm.example.com</code> with your DNS suffix. Enter the name alone, without a URL scheme or a wildcard.</li>
        </ul>
        <Commands where="Workstation · One checkout">{'one up sandbox --host root@203.0.113.10 --domain vm.example.com'}</Commands>
        <p><code>sandbox</code> names the new VM. One installs Incus, the software that runs VMs on this host, sets up networking and HTTPS, and boots the guest. The first image download can take several minutes. <Link href="/docs/providers/">VM runtime choices</Link> · <Link href="/docs/networking/https/">How an app gets HTTPS</Link></p>
        <h3>Respond to the installer</h3>
        <p>First, check the displayed SSH public-key path and fingerprint. Enter <code>y</code> to register this workstation through the host’s SSH connection. The private key stays on your workstation. Open the private owner claim URL printed by the installer in your browser.</p>
      </>,
      expect: "The CLI prints the SSH command, the private app URL and the dashboard URL. Use the owner claim URL for first-time browser setup.",
      trouble: <>For “release bundle not found”, return to the directory containing <code>dist/</code>. For a DNS rejection, <Link href="/docs/cloudflare/verify/">check the token and zone</Link>. For a timeout after DNS succeeds, <Link href="/docs/networking/https/">check HTTPS reachability</Link>. Retry with the same VM name, host, domain and runtime.</>,
    },
    {
      slug: "owner", title: "Claim the dashboard",
      content: <>
        <ol>
          <li>Open the full owner claim URL from the installer, including the part after <code>#</code>. It expires in 24 hours. One removes the token from the address bar after opening it.</li>
          <li>Create and confirm your owner password. Use at least 12 characters and at most 72 UTF-8 bytes. Save it in your password manager.</li>
          <li>Choose <strong>Authenticator app</strong> to scan the QR code or enter the setup key manually. Enter the six-digit code from the app. Alternatively, choose <strong>Use a passkey</strong> and confirm your device’s fingerprint, face or PIN prompt.</li>
          <li>Save the eight single-use recovery codes somewhere you can access if you lose your device. Select <strong>I’ve saved my codes</strong> to enter the dashboard.</li>
        </ol>
        <p>Future sign-ins require your password and one enrolled method. Use a recovery code after your password if your second factor is unavailable. In <strong>Settings → Account security</strong>, confirm your password and an existing factor to add a backup, replace an authenticator, remove a passkey or regenerate recovery codes. Keep at least one authenticator or passkey. Regenerating codes invalidates the entire previous set.</p>
        <p>Installation already saved a CLI profile on your workstation. A profile remembers which dashboard to contact and how to authenticate. To use another computer later, follow <Link href="/docs/machines/device/">Connect from another computer</Link>.</p>
        <h3>Recover owner access</h3>
        <p>If you lose a device, use another enrolled method or a recovery code to sign in. To change a factor, you’ll need to verify again with a fresh code or passkey. If you forget your password or have no usable method left, connect to the Linux host over SSH as an administrator.</p>
        <Commands where="Linux host · SSH session">{"sudo /opt/one/current/one reset-owner"}</Commands>
        <p>Keep the link private. Open it within 15 minutes, choose a new password and verify a new factor. Running the command again cancels the previous link. Completing setup replaces all factors and codes, signs out browsers and revokes CLI and API tokens. Save the new codes, sign in again and reconnect the CLI. SSH management approvals are revoked. Guest SSH keys stay authorized until removed in Settings.</p>
      </>,
      expect: "Your browser shows the Machines page and your first machine. Use the same signed-in browser to open its private app.",
      trouble: <>If your claim expired, SSH into the host and run <code>sudo /opt/one/current/one claim</code>. Open the new URL. On an upgrade from password-only sign-in, use this same command and enter your existing password. If authenticator codes fail, enable automatic time on your device and try the next code.</>,
    },
    {
      slug: "connect", title: "Check SSH and HTTPS",
      content: <>
        <p>On the installing workstation, connect using the VM name. One supplies the guest user, approved key and forwarded port.</p>
        <Commands where="Workstation">{'one ssh sandbox -- whoami\none open sandbox'}</Commands>
        <p>A fresh guest serves a welcome page. With the example suffix, its address is <code>https://sandbox.vm.example.com</code>. Use the same browser you signed in with to open the private app.</p>
      </>,
      expect: "SSH prints fleet and the browser loads your machine’s welcome page over trusted HTTPS.",
      trouble: <>If SSH times out, check the guest port from <code>one show sandbox</code> against your provider firewall. If HTTPS reaches the gateway but the app fails, check that the machine is running and its route points to the welcome service on port 18080.</>,
    },
  ],
};
