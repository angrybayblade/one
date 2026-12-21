import Link from "next/link";
import { Commands, checkout, pathSetup, type Guide } from "./guide";
import { selfHost } from "./self-host";
import { references } from "./deployment-reference";
import s from "./docs.module.css";

export { references };
const localEndpoint = "http://127.0.0.1:7080";
const localConsole = <a href={localEndpoint + "/machines/"}>local console</a>;
const repo = "https://github.com/angrybayblade/one/blob/main/docs/";

export const starts: Guide[] = [
  {
    slug: "demo", title: "Try the demo",
    description: "Explore the console and CLI on your computer with a simulated fleet.",
    steps: [
      {
        slug: "", title: "Start the local console",
        content: <>
          <p>You’ll need Git, Make, Go 1.26 or later and Node.js 24 or later with npm. The demo runs on your computer without a server, domain or hypervisor. <Link href="/docs/self-host/workstation/">Check your workstation tools</Link> before starting if any are missing. For the demo, use the commands below.</p>
          <Commands where="Workstation">{checkout + "\nnpm ci --prefix web\nONE_DEV_PROVIDER=demo make dev"}</Commands>
          <p>Keep this terminal running and open the {localConsole}. The default development session signs you in on loopback. If your demo is already running, go straight to the console.</p>
        </>,
        expect: "The Machines page opens. A fresh demo has an empty fleet and a Create machine button.",
        trouble: <>If port 7080 is in use, check which One instance is already running. If it is your demo, use it. To switch providers, stop the existing One development session in its terminal before starting this one.</>,
      },
      {
        slug: "create", title: "Create and open a machine",
        content: <>
          <p>In <a href={localEndpoint + "/machines/"}>Machines</a>, select <strong>Create machine</strong>. Enter <code>sandbox</code> (or an unused name), keep the default resources and confirm.</p>
          <p>Once the state reads <strong>Running</strong>, open the machine and follow its <strong>App URL</strong> in the Access panel. A private app may take you through the owner session first.</p>
        </>,
        expect: "The app opens a simulated route showing the machine and its guest port. The same machine appears when you return to Machines.",
        trouble: <>If the machine stays busy, check <a href={localEndpoint + "/activity/"}>Activity</a> for the operation result. For a real guest shell, use <Link href="/docs/firecracker/">Firecracker on a Mac</Link> or <Link href="/docs/self-host/">a Linux host</Link>.</>,
      },
      {
        slug: "device", title: "Connect the CLI",
        content: <>
          <p>Open a second terminal in the checkout. Use a separate demo profile so the CLI remembers this fleet independently of your other installations.</p>
          <Commands where="Workstation · second terminal">{pathSetup + '\nexport ONE_PROFILE="$PWD/.one/demo-profile.json"\none login --endpoint ' + localEndpoint}</Commands>
          <p>Enter the code from your terminal on the approval page. Check the request age, source IP and SSH fingerprint before approving. Keep this terminal for the remaining commands.</p>
          <Commands where="Workstation">{'one list\none show sandbox'}</Commands>
        </>,
        expect: "The CLI lists the machine you created in the browser and shows the same resources and private app URL.",
        trouble: <>If the browser didn’t open, run <code>one login --endpoint http://127.0.0.1:7080 --no-browser</code> and open the printed link. Start a new request if its ten-minute code expired.</>,
      },
    ],
  },
  {
    slug: "firecracker", title: "Run Firecracker on a Mac",
    description: "Boot a real Linux guest, get a shell and open its private app on localhost.",
    steps: [
      {
        slug: "", title: "Start the development host",
        content: <>
          <p>On an M3 or newer Mac running macOS 15 or later, Lima runs a Linux host on your Mac. Nested virtualization lets that host run Firecracker guests inside it. Install Git, Make, Homebrew, Go 1.26+ and Node.js 24+ with npm first. <Link href="/docs/self-host/workstation/">Workstation tool checklist</Link> · <Link href="/docs/providers/firecracker/">How Firecracker runs a guest</Link></p>
          <p>Already have the local Firecracker console running? <Link href="/docs/firecracker/profile/">Go straight to selecting your fleet.</Link></p>
          <Commands where="Mac terminal">{checkout + "\nnpm ci --prefix web\nbrew install lima\nmake dev-firecracker"}</Commands>
          <p>Leave this terminal running. The first launch downloads the Linux host and guest images and can take several minutes. Open the {localConsole} when it is ready.</p>
        </>,
        expect: "Machines opens on your Mac. Settings shows Firecracker as the runtime.",
        trouble: <>If nested virtualization is unavailable, try the <Link href="/docs/demo/">simulated fleet</Link> or use a <Link href="/docs/self-host/">Linux KVM host</Link>. If another One development session occupies the ports, stop it in its terminal before switching providers.</>,
      },
      {
        slug: "profile", title: "Select your local fleet",
        content: <>
          <p>Open a second terminal on your Mac in the One checkout. The development host created a device key and profile here. Select that profile before running fleet commands.</p>
          <Commands where="Mac terminal · repository root">{pathSetup + '\nexport ONE_PROFILE="$PWD/.one/firecracker/profile.json"\none list'}</Commands>
          <p>Keep using this terminal. Compare the names in the output with the {localConsole}. An empty list is expected on a new host.</p>
        </>,
        expect: "The command prints a fleet table. Its machine names match the local console.",
        trouble: <>If the CLI asks you to log in or shows a different fleet, confirm you ran the export from the checkout used by <code>make dev-firecracker</code>. Check that <code>.one/firecracker/profile.json</code> exists there.</>,
      },
      {
        slug: "connect", title: "Create a guest and connect",
        content: <>
          <p>Choose an unused machine name. The examples use <code>sandbox</code>. Defaults are 1 vCPU, 1 GiB of memory and a 10 GiB disk. If you already have a running machine, skip creation and use its name in the SSH command.</p>
          <Commands where="Mac terminal">{'one up sandbox\none ssh sandbox'}</Commands>
          <Commands where="Guest shell">{'whoami\nexit'}</Commands>
        </>,
        expect: "SSH opens a shell. The guest prints fleet for whoami, and exit returns you to your Mac.",
        trouble: <>If creation fails, check <a href={localEndpoint + "/activity/"}>Activity</a> and <code>one host status</code>. If SSH fails, verify the machine is Running and that you selected this checkout’s Firecracker profile.</>,
      },
      {
        slug: "open", title: "Open the private app",
        content: <>
          <p>Back on your Mac, open the guest’s built-in welcome page. Substitute your machine name if you used a different one.</p>
          <Commands where="Mac terminal">{'one open sandbox'}</Commands>
          <p>The browser opens <code>http://sandbox.localhost:7080</code>. The dev gateway serves local HTTP. The local login handoff needs cookies between the dashboard and the app. Your deployed gateway uses HTTPS under a shared domain. Public certificates can disclose app hostnames even when the app is private.</p>
        </>,
        expect: "After owner access is confirmed, the guest’s welcome page opens at the machine’s own address.",
        trouble: <>Use <code>one open sandbox --print</code> to see the URL, then open it in the browser you use for the console. Check <strong>Access</strong> on the machine page for private visibility and guest port 18080.</>,
      },
    ],
  },
  selfHost,
];

export const tasks: Guide[] = [
  {
    slug: "machines", title: "Manage a machine",
    description: "Create a VM, connect over SSH, change its resources and serve your own app.",
    steps: [
      {
        slug: "", title: "Create a machine in your fleet",
        content: <>
          <p>Open <a href="/machines/">Machines</a> in the dashboard you want to use. On a local developer instance, check the runtime in Settings if you have used both the demo and Firecracker.</p>
          <p>Select <strong>Create machine</strong>, choose an unused name such as <code>sandbox</code> and review the CPU, memory and disk. Keep the defaults for a first guest, then confirm. The machine uses your fleet’s approved device keys.</p>
          <p>If your workstation already has a profile for this fleet, you can perform the same creation from the CLI.</p>
          <Commands where="Workstation · CLI equivalent">{'one up sandbox'}</Commands>
        </>,
        expect: "The machine appears in the fleet. When it reaches Running, open its detail page to find the SSH command and private app URL in Access.",
        trouble: <>Open <a href="/activity/">Activity</a> to see the operation result. If the host has too little capacity, choose resources within the available allocation or free capacity first.</>,
      },
      {
        slug: "device", title: "Connect from another computer",
        content: <>
          <p>Install the native One CLI on the new workstation with <code>make install</code> from the checkout. Run login with your dashboard’s full URL.</p>
          <Commands where="New workstation">{pathSetup + '\none login --endpoint https://one.vm.example.com'}</Commands>
          <p>Sign in as the owner and enter the code printed by this workstation. Check the request age and source IP. Compare the SSH fingerprint against the terminal before approving. Approval grants fleet management access. Approving a key also grants SSH with sudo on existing and future machines.</p>
          <p>For fleets using the SSH gateway, return to the terminal and type <code>y</code> to let One update <code>~/.ssh/config</code>. You can then use <code>ssh sandbox.vm.example.com</code>. Press Enter to skip this step and use <code>one ssh</code>. You can enable hostname SSH later with <code>one ssh-config install</code>.</p>
          <Commands where="New workstation">{'one list\none ssh sandbox'}</Commands>
        </>,
        expect: "Your machines appear in one list. For a running real VM, one ssh opens a shell as fleet.",
        trouble: <>On a headless workstation add <code>--no-browser</code> to login. In Settings, check device key synchronization. Stopped machines receive key updates when next started through One.</>,
      },
      {
        slug: "resources", title: "Change CPU, memory or disk",
        content: <>
          <p>Check free host capacity. Stopping a VM takes its app and SSH offline but keeps its disk. Choose a quiet time for the change. The example grows a default machine.</p>
          <Commands where="Workstation">{'one host status\none stop sandbox\none resize sandbox --cpu 2 --memory 2GiB --disk 20GiB\none start sandbox\none show sandbox'}</Commands>
          <p>You can also stop the machine, select <strong>Resize</strong> in Configuration, and start it again in the console. Omitted CLI resource flags keep their current values. Disk size can only grow.</p>
        </>,
        expect: "The machine is Running with the new allocation and its existing files.",
        trouble: <>If admission rejects a resize, compare the requested increase with available capacity after the host reserve. A failed resize may leave the VM stopped. Start it again when you’re ready.</>,
      },
      {
        slug: "app", title: "Serve an app from a guest port",
        content: <>
          <p>On a real VM, run your app on its guest network interface. To try a temporary page, run the example in the guest and leave that shell open.</p>
          <Commands where="Guest shell">{'mkdir -p ~/one-example\nprintf "%s\\n" "Hello from my VM" > ~/one-example/index.html\npython3 -m http.server 8000 --bind 0.0.0.0 --directory ~/one-example'}</Commands>
          <p>In a separate workstation terminal with your fleet profile selected, route the private app URL to port 8000. In the console, the equivalent controls are <strong>Guest port</strong> and <strong>Visibility</strong> in the machine’s Access panel.</p>
          <Commands where="Workstation">{'one share sandbox --port 8000 --visibility private\none open sandbox'}</Commands>
          <p>Open a private app in its own browser tab. Requests and WebSockets from sibling apps are blocked. Public allows anonymous visitors. Changing the port or visibility closes existing connections. Disabled closes the app route. To restore the welcome page, change the port back to 18080 and stop the example server with Ctrl+C in the guest.</p>
        </>,
        expect: "Your browser displays Hello from my VM at the machine’s existing URL.",
        trouble: <>If the gateway cannot reach the app, confirm the guest process is still running, listening on <code>0.0.0.0:8000</code>, and the saved port matches.</>,
      },
    ],
  },
  {
    slug: "credentials", title: "Use an outbound credential",
    description: "Let selected machines call an API with a token stored on the host.",
    steps: [
      {
        slug: "", title: "Store a shared credential",
        content: <>
          <p>From <a href="/settings/">Settings</a>, open <strong>Shared outbound credentials → Add credential</strong>. For a GitHub token, use the following fields, enter the credential value, and select <strong>Create credential</strong>.</p>
          <dl className={s.fields}>
            <div><dt>Name</dt><dd><code>github-reader</code></dd></div>
            <div><dt>API hostname</dt><dd><code>api.github.com</code></dd></div>
            <div><dt>Credential header</dt><dd><code>Authorization</code></dd></div>
            <div><dt>Guest environment variable</dt><dd><code>GITHUB_TOKEN</code></dd></div>
          </dl>
          <p>Alternatively, load the upstream token into <code>GITHUB_TOKEN</code> on your workstation and run the command below. One encrypts the token on the host. Back up the encryption key separately as described in <a href={repo + "EGRESS.md#credential-storage-and-recovery"}>credential recovery</a>.</p>
          <Commands where="Workstation">{'one credentials create github-reader --host api.github.com --secret-env GITHUB_TOKEN --guest-env GITHUB_TOKEN'}</Commands>
        </>,
        expect: "The credential appears in Settings as Unassigned until you grant a machine access.",
        trouble: <>If the CLI reports a missing secret, check that the named variable is exported in the same workstation terminal. Keep its value out of commands, screenshots and support messages.</>,
      },
      {
        slug: "grant", title: "Grant a VM access",
        content: <>
          <p>On the machine page, open <strong>Outbound credentials → Configure grant</strong>, select the shared credential and save. Any process in that VM with its placeholder can use the grant on every API path at that hostname within the token’s upstream permissions.</p>
          <Commands where="Workstation · CLI equivalent">{'one egress grant sandbox --credential github-reader\none egress list sandbox'}</Commands>
          <p>After guest synchronization, start a fresh SSH session. The guest receives a machine-specific placeholder in <code>GITHUB_TOKEN</code>. With GitHub CLI installed in the guest, try a read-only call.</p>
          <Commands where="Workstation">{'one ssh sandbox -- gh api user --jq .login'}</Commands>
        </>,
        expect: "For a personal GitHub token with access to /user, GitHub returns the account login.",
        trouble: <>An existing shell keeps its old environment. Reconnect after sync and verify the grant’s hostname and variable name. Services outside SSH can read the placeholder from <code>/etc/one/egress/api.github.com.token</code>.</>,
      },
      {
        slug: "rotate", title: "Rotate or revoke access",
        content: <>
          <p>To rotate, issue a replacement at the upstream service and export it into your workstation environment. Update One’s copy, verify a request works, then retire the old token upstream.</p>
          <Commands where="Workstation · rotate">{'one credentials rotate github-reader --secret-env GITHUB_TOKEN'}</Commands>
          <p>To remove this machine’s access, revoke its hostname grant. Other machines using the same credential keep their grants.</p>
          <Commands where="Workstation · revoke">{'one egress revoke sandbox --host api.github.com\none credentials list'}</Commands>
        </>,
        expect: "Rotation keeps the existing guest placeholder working. After revocation the machine is no longer listed for this credential.",
        trouble: <>To delete the shared credential itself, revoke its remaining machine grants first. See the <a href={repo + "EGRESS.md"}>outbound credentials reference</a> for other APIs and recovery.</>,
      },
    ],
  },
];

export const guides = [...starts, ...tasks, ...references];

export function stepUrl(guide: Guide, index: number) {
  const step = guide.steps[index];
  return `/docs/${guide.slug}/${step.slug ? step.slug + "/" : ""}`;
}
