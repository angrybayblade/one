# DNS providers

One uses a DNS provider to publish the fleet’s public IPv4 address. You choose the provider once when installing the host. The same choice applies to every VM, independently of the VM runtime and where the server is hosted.

## Choose a provider

Run `one providers dns` on your workstation. Each line gives a provider name and the environment variable the installer reads for its credential. Cloudflare is the default and the only adapter shipped today. Existing Cloudflare installations also use that default when their config omits `dns_provider`.

For Cloudflare, load a zone-scoped token into `CLOUDFLARE_API_TOKEN` and run the following from the release checkout. Replace the SSH destination and domain with your own. You can omit `--dns cloudflare`. [Create and load the token](DEPLOYMENT.md#authorize-dns-changes-in-cloudflare)

```sh
one up sandbox --host root@203.0.113.10 --domain vm.example.com --dns cloudflare
```

One publishes `one.vm.example.com` for the dashboard and `*.vm.example.com` for the VMs. The wildcard covers subsequent machines. On the host, the controller reads `dns_provider` and `dns_credential_file` from `/etc/one/config.json` and rechecks the records every five minutes. For Cloudflare the credential file is `/etc/one/cloudflare.token`, mode 0600. To rotate the token, replace the file with the new value while preserving its owner and permissions. To check immediately, run `sudo /opt/one/current/one dns-sync --config /etc/one/config.json` on the host.

## Add an adapter

The installer and controller use the same Go interface. One supplies the suffix and desired A records. The adapter talks to the authoritative DNS service. Caddy handles certificate issuance and renewal. [Interface definition](../dnsprovider/provider.go)

1. Implement `EnsureA(ctx context.Context, suffix string, records []dnsprovider.ARecord) error`. Each record carries a fully qualified name without a trailing dot and an IPv4 address. A name may start with `*.`. Discover the authoritative zone for the suffix, including when the suffix is a subdomain of that zone.
2. Create missing records and accept existing records that already resolve directly to the requested address. Return an error on conflicts and preserve unrelated records. Honor context cancellation and support retry after a partial write. Errors appear in host status, so use messages that are safe to display.
3. Provide a constructor with signature `func([]byte) (dnsprovider.Provider, error)`. The installer calls it to validate the credential before contacting the host. Parse credentials locally in the constructor and make network calls during `EnsureA`. The credential may be a token or structured data such as JSON.
4. Add one entry in `dnsProviders` with a stable lowercase provider name, credential environment variable, and constructor. Both `one providers dns` and `one up --dns NAME` use this registry. [Registry](../internal/one/dns.go) · [Cloudflare implementation](../dnsprovider/cloudflare.go)
5. Test a missing record, a matching record, a conflicting record, and retry after partial success against a test DNS API. Run `make test`, then `make release` to build the adapter into both the workstation CLI and Linux bundles. Use `one providers dns` to check that your build includes it.
