"use client";

import { ChevronRight, KeyRound, LogOut, RotateCw, Trash2 } from "lucide-react";
import { useState, type FormEvent, type ReactNode } from "react";
import { Button, Copy } from "../design-system/components";
import { SectionAction, SectionHead, SteelPanel } from "../design-system/composition";
import { api } from "./api";
import { Modal } from "./console-modal";
import type { Gateway, Key, Token, VM } from "./console-screen";
import { OwnerAuth, type FactorChange, type OwnerSession } from "./owner-auth";
import { SharedCredentialsPanel } from "./shared-credentials-panel";

type Editor =
  | { action: "connect" | "key" | "token" | "password" | "logout" }
  | { action: "remove"; key: Key }
  | { action: "revoke"; token: Token }
  | { action: "saved"; secret: string };

type SettingsProps = {
  keys: Key[];
  tokens: Token[];
  gateway: Gateway | null;
  vms: VM[];
  session: OwnerSession;
  guestGrants?: boolean;
  loginCommand: string;
  installCommand?: string;
  managementCommand?: string;
  managementError?: string;
  managementFingerprint?: string;
  refresh: () => Promise<void>;
  refreshSession: () => Promise<void>;
  onNotice: (message: string) => void;
};

const timestamp = (value: string) => new Date(value).toLocaleString(undefined, {
  month: "short", day: "numeric", year: "numeric", hour: "2-digit", minute: "2-digit",
});

function Records({ label, columns, children }: {
  label: string;
  columns: string[];
  children: ReactNode;
}) {
  return (
    <div className="table-scroll" role="region" aria-label={label} tabIndex={0}>
      <table className="credential-table settings-table">
        <thead><tr>
          {columns.map(column => <th scope="col" key={column}>{column}</th>)}
          <th scope="col"><span className="sr-only">Actions</span></th>
        </tr></thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  );
}

function RemoveButton({ label, onClick, disabled = false }: {
  label: string; onClick: () => void; disabled?: boolean;
}) {
  return (
    <button type="button" className="icon-button" aria-label={label} disabled={disabled}
      title={disabled ? "Add another factor before removing this one" : label} onClick={onClick}>
      <Trash2 size={15} />
    </button>
  );
}

function accessStatus(vm: VM) {
  switch (vm.access_status) {
    case "error": return vm.access_error || "Access needs attention";
    case "pending": return vm.state === "stopped" ? "Updates on next start" : "Syncing…";
    case "not_configured": return "No approved devices";
    case "ready": return "Up to date";
    default: return "Status unavailable";
  }
}

function FleetAccess({ vms, authority }: { vms: VM[]; authority?: string }) {
  if (!vms.length && !authority) return null;
  const errors = vms.filter(vm => vm.access_status === "error").length;
  const synced = vms.filter(vm => vm.access_status === "ready").length;
  return (
    <details className="fleet-access">
      <summary>
        <ChevronRight size={14} />
        Fleet access
        {vms.length > 0 && <small className={errors ? "danger" : ""}>
          {errors ? `${errors} ${errors === 1 ? "machine needs" : "machines need"} attention` : `${synced} of ${vms.length} up to date`}
        </small>}
      </summary>
      {authority && <div className="authority">
        <strong>Fleet host authority</strong>
        <code>{authority}</code>
        <Copy value={authority} label="Copy host authority fingerprint" />
      </div>}
      {vms.map(vm => (
        <div key={vm.id} aria-label={`SSH access for ${vm.name}`}>
          <code>{vm.name}</code>
          <span className={vm.access_status === "error" ? "danger" : ""}>{accessStatus(vm)}</span>
        </div>
      ))}
    </details>
  );
}

export function AccessSettings(props: SettingsProps) {
  const { keys, gateway, vms, session, guestGrants, refreshSession, onNotice } = props;
  const managers = props.tokens.filter(t => t.kind === "management-ssh");
  const tokens = props.tokens.filter(t => t.kind !== "management-ssh");
  const [editor, setEditor] = useState<Editor | null>(null);
  const [factor, setFactor] = useState<FactorChange | null>(null);
  const canRemove = (session.passkeys ?? 0) + Number(!!session.totp) > 1;

  return <>
    <SteelPanel className="credentials-panel" label="SSH access">
      <SectionHead number="01" title="SSH access">
        <SectionAction onClick={() => setEditor({ action: "connect" })}>Add device</SectionAction>
      </SectionHead>
      {!keys.length ? <p className="section-description">No approved guest keys yet.</p> :
        <Records label="Approved devices" columns={gateway?.authority
          ? ["Device", "Fingerprint", "Last connected", "Sessions"] : ["Device", "Fingerprint"]}>
          {keys.map(key => {
            const last = tokens.filter(t => t.key_id === key.id)
              .map(t => gateway?.last[t.id]).filter(Boolean).sort().at(-1);
            return <tr key={key.id}>
              <td><strong>{key.name}</strong></td>
              <td><code>{key.fingerprint || `${key.public_key.slice(0, 42)}…`}</code></td>
              {gateway?.authority && <>
                <td data-label="Last connected">{last ? timestamp(last) : "Never"}</td>
                <td data-label="Sessions">{gateway.sessions.filter(s => s.device === key.id).length}</td>
              </>}
              <td><RemoveButton label={`Remove key ${key.name}`} onClick={() => setEditor({ action: "remove", key })} /></td>
            </tr>;
          })}
        </Records>}
      {managers.length > 0 && <Records label="SSH management" columns={["Management key", "Expires", "Sessions"]}>
        {managers.map(token => <tr key={token.id}>
          <td><code>{token.name}</code></td>
          <td data-label="Expires">{timestamp(token.expires)}</td>
          <td data-label="Sessions">{gateway?.sessions?.filter(s => s.management && s.credential === token.id).length ?? 0}</td>
          <td><RemoveButton label={`Revoke management key ${token.name}`} onClick={() => setEditor({ action: "revoke", token })} /></td>
        </tr>)}
      </Records>}
      <FleetAccess vms={vms} authority={gateway?.authority} />
    </SteelPanel>

    <SteelPanel className="credentials-panel" label="API tokens">
      <SectionHead number="02" title="API tokens">
        <SectionAction onClick={() => setEditor({ action: "token" })}>Create token</SectionAction>
      </SectionHead>
      {!tokens.length ? <p className="section-description">No API tokens yet.</p> :
        <Records label="Issued tokens" columns={["Token", "Linked device", "Expires"]}>
          {tokens.map(token => <tr key={token.id}>
            <td><strong>{token.name}</strong></td>
            <td data-label="Linked device">{keys.find(key => key.id === token.key_id)?.name || "—"}</td>
            <td data-label="Expires">{timestamp(token.expires)}</td>
            <td><RemoveButton label={`Revoke token ${token.name}`} onClick={() => setEditor({ action: "revoke", token })} /></td>
          </tr>)}
        </Records>}
    </SteelPanel>

    {guestGrants !== undefined && <SharedCredentialsPanel guestGrants={guestGrants} onNotice={onNotice} />}

    {session.password_configured && <SteelPanel className="credentials-panel" label="Account security">
      <SectionHead number={guestGrants !== undefined ? "04" : "03"} title="Account security">
        <SectionAction onClick={() => setFactor({ action: "add" })}>Set up a factor</SectionAction>
      </SectionHead>
      <Records label="Sign-in methods" columns={["Method", "Status"]}>
        {session.totp && <tr>
          <td><strong>Authenticator app</strong></td>
          <td>Enabled</td>
          <td><RemoveButton label="Remove authenticator app" disabled={!canRemove}
            onClick={() => setFactor({ action: "remove-totp" })} /></td>
        </tr>}
        {session.passkey_ids?.map(id => {
          const last = session.passkey_last_used?.[id];
          return <tr key={id}>
            <td><strong>Passkey</strong> <code>{id.slice(0, 8)}</code></td>
            <td>{last ? `Last used ${timestamp(last)}` : "Never used"}</td>
            <td><RemoveButton label={`Remove passkey ${id.slice(0, 8)}`} disabled={!canRemove}
              onClick={() => setFactor({ action: "remove-passkey", target: id })} /></td>
          </tr>;
        })}
        <tr>
          <td><strong>Recovery codes</strong></td>
          <td>{session.recovery_remaining ?? 0} remaining</td>
          <td><button className="icon-button" aria-label="Regenerate recovery codes" title="Regenerate recovery codes"
            onClick={() => setFactor({ action: "regenerate" })}><RotateCw size={15} /></button></td>
        </tr>
      </Records>
      <div className="security-actions">
        <Button kind="ghost" onClick={() => setEditor({ action: "password" })}><KeyRound size={14} />Change password</Button>
        <Button kind="ghost" onClick={() => setEditor({ action: "logout" })}><LogOut size={14} />Sign out everywhere</Button>
      </div>
    </SteelPanel>}

    {factor && <OwnerAuth session={session} manage={{ change: factor, close: () => setFactor(null) }} onDone={refreshSession} />}
    {editor && <AccessEditor key={editor.action} {...props} editor={editor} edit={setEditor} />}
  </>;
}

function AccessEditor({ editor, edit, gateway, loginCommand, managementCommand, managementError, managementFingerprint, installCommand, refresh, refreshSession, onNotice }: SettingsProps & {
  editor: Editor; edit: (editor: Editor | null) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const close = () => edit(null);
  const { action } = editor;

  if (action === "connect") {
    return <Modal title="Connect this computer" close={close}>
      <div className="access-dialog">
        {managementError && <p role="alert">{managementError}</p>}
        {managementCommand && <>
          <strong>Manage machines with SSH</strong>
          <div className="code-copy"><code>{managementCommand}</code><Copy value={managementCommand} label="Copy management SSH command" /></div>
          <small>Host key <code className="device-fingerprint">{managementFingerprint}</code></small>
        </>}
        {installCommand && <>
          <strong>Install the CLI</strong>
          <div className="code-copy"><code>{installCommand}</code><Copy value={installCommand} label="Copy CLI installer" /></div>
        </>}
        <p>Sign in to the CLI and approve the code in your browser.</p>
        <div className="code-copy"><code>{loginCommand}</code><Copy value={loginCommand} label="Copy CLI login command" /></div>
        {gateway?.authority && <p>Return to the terminal to enable hostname SSH, or run <code>one ssh-config install</code> later.</p>}
        <div className="modal-actions">
          <Button kind="ghost" onClick={() => edit({ action: "key" })}>Add a public key manually</Button>
          <Button onClick={close}>Done</Button>
        </div>
      </div>
    </Modal>;
  }

  if (action === "saved") {
    return <Modal title="Copy your token now" dismissible={false} close={close}>
      <div className="access-dialog">
        <p>This token is shown only once. Save it somewhere secure.</p>
        <div className="code-copy"><code>{editor.secret}</code><Copy value={editor.secret} label="Copy API token" /></div>
        <div className="modal-actions"><Button onClick={close}>I’ve saved it</Button></div>
      </div>
    </Modal>;
  }

  const title = {
    key: "Add SSH key", token: "Create token", password: "Change password",
    logout: "Sign out everywhere", remove: "Remove SSH key", revoke: editor.action === "revoke" && editor.token.kind === "management-ssh" ? "Revoke management key" : "Revoke token",
  }[action];

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    const data = new FormData(event.currentTarget);
    setBusy(true);
    setError("");
    try {
      switch (editor.action) {
        case "key":
          await api("/keys", "POST", { name: data.get("name"), public_key: data.get("key") });
          onNotice("SSH key approved. Updating fleet access.");
          break;
        case "remove":
          await api("/keys/" + editor.key.id, "DELETE");
          onNotice("Key revoked. Updating fleet access.");
          break;
        case "token": {
          const result = await api<{ token: string }>("/tokens", "POST", { name: data.get("name") });
          edit({ action: "saved", secret: result.token });
          await refresh();
          return;
        }
        case "revoke":
          await api("/tokens/" + editor.token.id, "DELETE");
          onNotice(editor.token.kind === "management-ssh" ? "Management key revoked." : "Token revoked.");
          break;
        case "password":
        case "logout": {
          const change = editor.action === "password";
          await api(change ? "/password" : "/logout-all", "POST", {
            current_password: data.get("current_password"),
            ...(change ? { new_password: data.get("new_password") } : {}),
          });
          await refreshSession();
          close();
          return;
        }
      }
      await refresh();
      close();
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return <Modal title={title} pending={busy} close={close}>
    <form onSubmit={submit} className="credential-editor">
      {action === "key" && <>
        <p>This key grants access to every machine.</p>
        <label>Key name<input name="name" required maxLength={100} placeholder="My laptop" /></label>
        <label>Public key<textarea name="key" required rows={3} spellCheck={false} placeholder="ssh-ed25519 AAAA…" /></label>
      </>}
      {action === "token" && <>
        <p>Tokens can manage machines and outbound credentials. Only the owner dashboard can issue tokens or approve SSH keys.</p>
        <label>Token name<input name="name" required maxLength={100} placeholder="Local CLI" /></label>
      </>}
      {action === "remove" && <>
        <p>Remove <strong>{editor.key.name}</strong> from every machine?</p>
        {editor.key.fingerprint && <code>{editor.key.fingerprint}</code>}
        <p>{gateway?.authority
          ? "Active tunnels will close. Detached processes may continue."
          : "Existing sessions stay open. Stopped machines update on their next start."}</p>
      </>}
      {action === "revoke" && <p>Revoke <strong>{editor.token.name}</strong> (expires {timestamp(editor.token.expires)})? It will stop working immediately.</p>}
      {(action === "password" || action === "logout") && <>
        <p>This signs out all browsers, revokes CLI and API tokens, and disconnects SSH management sessions. Guest SSH keys stay authorized. Management keys will need approval again.</p>
        <div className={action === "password" ? "credential-fields" : undefined}>
          <label>Current password<input type="password" name="current_password" autoComplete="current-password" required /></label>
          {action === "password" && <label>New password<input type="password" name="new_password" autoComplete="new-password" required minLength={12} /></label>}
        </div>
      </>}
      {error && <p className="alert error" role="alert">{error}</p>}
      <div className="modal-actions">
        <Button type="button" kind="ghost" onClick={close} disabled={busy}>Cancel</Button>
        <Button type="submit" kind={["remove", "revoke", "logout"].includes(action) ? "danger" : "silver"} disabled={busy}>{title}</Button>
      </div>
    </form>
  </Modal>;
}
