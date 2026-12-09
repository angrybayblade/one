# Outbound credentials

A grant lets applications in one VM call an HTTPS API at its normal hostname using a placeholder credential. The controller replaces that placeholder for an approved request and establishes a separately verified TLS connection to the API. Configure a grant in **Machines → your machine → Outbound credentials** or with the CLI. The bundled Incus, Firecracker, and QEMU runtimes support enrollment. The demo simulates machines and has no guest network.

## Share a credential across machines

Create a named credential in **Settings → Shared outbound credentials** or on your workstation. A credential has one upstream HTTPS hostname and one authentication header. Each linked machine gets its own placeholder and can use the token on every API path at that hostname. Creating a credential grants access to zero machines.

```sh
one credentials create github-reader --host api.github.com --secret-env GITHUB_TOKEN --guest-env GITHUB_TOKEN
one egress grant playground --credential github-reader
one egress grant worker --credential github-reader
one credentials list
```

In the console, open a machine’s **Outbound credentials → Configure grant**, choose the named credential and save the grant. Repeat with other credentials to give the same machines access to several services. Each VM supports one grant per hostname.

`--secret-env` names the workstation variable containing the upstream secret. The optional `--guest-env` names the variable One sets to the machine’s placeholder in new SSH sessions for the `fleet` user, including remote commands. After guest sync, run `one ssh playground -- gh api repos/angrybayblade/one/issues`. Existing shells retain their environment. Services launched independently of SSH can read the placeholder from `/etc/one/egress/api.github.com.token`.

To configure an existing credential, choose **Environment** in Settings or run `one credentials set-env github-reader GITHUB_TOKEN`. All linked machines pick up the change through guest sync, including stopped machines on their next start. Use `one credentials set-env github-reader --clear` to remove the variable while retaining the grant. Each variable name can belong to one grant per machine.

To rotate the stored value, update the environment variable on your workstation, then run:

```sh
one credentials rotate github-reader --secret-env GITHUB_TOKEN
```

The gateway uses the new value on the next approved request from every linked VM. Guest placeholders stay valid. Rotation updates One’s copy of a token. Issue and retire tokens with the upstream service according to its lifecycle.

List the linked machines in Settings or with `one credentials list`. Revoke each machine independently. Deleting a machine also releases its grants. Once the last grant is gone, the owner can delete the credential.

```sh
one egress revoke playground --host api.github.com
one egress revoke worker --host api.github.com
one credentials delete github-reader
```

The API and CLI return credential names, hosts, headers and linked machines. The secret value is write-only through the management API. Shared values are stored in the controller’s mode-0600 SQLite database alongside machine-only credentials. The database and its backups contain recoverable secrets and rely on host filesystem permissions and any disk or backup encryption you configure.

## GitHub

On your workstation, populate `GITHUB_INSTALLATION_TOKEN` with a token scoped to the repository and permissions you intend to delegate. For example, use a token with issue-read permission for one repository.

```sh
one egress grant playground --host api.github.com --secret-env GITHUB_INSTALLATION_TOKEN --guest-env GITHUB_TOKEN
```

In a fresh SSH session, `gh` picks up the machine’s placeholder automatically.

```sh
gh api repos/angrybayblade/one/issues
```

Reapply the grant to replace an expiring upstream token. One uses the credential supplied by the owner. GitHub App installation tokens expire after one hour. [GitHub installation tokens](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app)

## Doppler

Use a read-only Doppler service token scoped to the intended project config. On the workstation, load it into `DOPPLER_SERVICE_TOKEN` and grant the VM access to the Doppler API.

```sh
one egress grant playground --host api.doppler.com --secret-env DOPPLER_SERVICE_TOKEN
```

Inside the VM, the CLI can use the placeholder in its usual token environment variable.

```sh
DOPPLER_TOKEN="$(cat /etc/one/egress/api.doppler.com.token)" \
  doppler run -- ./my-app
```

The service token stays on the host. Downloaded config values reach the application, and Doppler can cache them in the guest. Revoking a grant blocks future gateway requests. Previously downloaded data and requests already in flight have their own lifetimes. [Doppler service tokens and fallback cache](https://docs.doppler.com/docs/service-tokens)

## Manage grants

```sh
one egress list playground
one egress revoke playground --host api.doppler.com
one egress sync playground
```

Each VM and hostname pair has one grant. Saving it again replaces its credential. The gateway forwards API requests on every path, including their query strings and bodies. The upstream token’s permissions determine what each VM can do. The gateway excludes CONNECT tunnels and TRACE diagnostics, which can echo authentication headers. Choose `--header X-Api-Key` for a raw API key. The default `Authorization` mode accepts a bearer or GitHub-style token placeholder and sends a bearer token upstream.

The controller checks the immutable machine ID, source IP, hostname, and placeholder for every request. Every process in that VM can exercise its grants. Grants are independent of inbound app visibility. Policies take effect at the host immediately. Running guests synchronize their trust and hostname mappings through the provider management channel. Stopped guests synchronize on their next start. `one egress sync` retries enrollment after resolving a guest setup error.

Existing grants also cover every API path and method after upgrading the controller. Their guest placeholders and certificates stay valid. Remove the former `--path` and `--method` flags from scripts that create grants.

## Network and trust

Enrollment adds the granted hostname to the guest’s hosts file at `192.0.2.1`. Host nftables redirects guest TCP 443 traffic to that address to a TLS listener on port 7443 on the private bridge or TAP gateway. Other destinations keep their ordinary routes. Upstream resolution uses the host network and public IPv4. Existing installations need the updated host firewall rules and runtime package. Redeploy the host bundle using the [installation procedure](DEPLOYMENT.md).

Each VM/hostname grant has a dedicated CA and leaf certificate. Only the public CA is installed in the guest. The controller discards the CA signing key after issuing the leaf. The leaf is valid for one year. Reapplying a grant in its final 30 days issues a new certificate and synchronizes guest trust. Clients must use the guest’s hostname mapping, TCP HTTPS, and a trust store containing the installed CA. Certificate pinning, mutual TLS, and request-signing schemes require separate integration.

The controller stores upstream credentials and gateway leaf keys in the host’s owner-only fleet database. Protect its backups as credentials. The management API exposes grant metadata. The gateway forwards request bodies and returns upstream responses to the guest, so grant access to API hosts you trust to handle the credential. Direct connections to other destinations remain available under the host’s usual egress policy.

The architecture guide tracks the isolation and diagnostics work required before unrelated tenants share a controller. See [multi-tenant egress gaps](ARCHITECTURE.md#multi-tenant-egress-gaps).
