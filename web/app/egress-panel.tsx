"use client";

import { useEffect, useRef, useState, type FormEvent } from "react";
import Link from "next/link";
import { GuestEnvField, type SharedCredential } from "./shared-credentials-panel";
import { KeyRound, Plus, Unlink } from "lucide-react";
import { Button } from "../design-system/components";
import { SteelPanel } from "../design-system/composition";
import { api } from "./api";
import { Modal } from "./console-modal";

type Rule = { credential?: string; host: string; header: string; guest_env?: string };
type Policy = { state: "pending" | "synced" | "error"; rules: Rule[] };

export function EgressPanel({ name, id, running }: { name: string; id: string; running: boolean }) {
  const endpoint = `/vms/${encodeURIComponent(name)}/egress`;
  const [policy, setPolicy] = useState<Policy | null>(null);
  const [error, setError] = useState("");
  const [refreshError, setRefreshError] = useState("");
  const [busy, setBusy] = useState(false);
  const [editing, setEditing] = useState(false);
  const [credentials, setCredentials] = useState<SharedCredential[]>([]);
  const [selected, setSelected] = useState("");
  const shared = credentials.find(c => c.name === selected);
  const sequence = useRef(0);

  useEffect(() => {
    let closed = false;
    let timer: ReturnType<typeof setTimeout>;
    async function refresh() {
      const version = sequence.current;
      try {
        const current = await api<Policy>(endpoint);
        if (!closed && version === sequence.current) {
          setPolicy(current);
          setRefreshError("");
        }
      } catch (e) {
        if (!closed && version === sequence.current) setRefreshError((e as Error).message);
      } finally {
        if (!closed) timer = setTimeout(refresh, 4000);
      }
    }
    void refresh();
    return () => { closed = true; clearTimeout(timer); };
  }, [endpoint]);

  async function openEditor() {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      const entries = await api<SharedCredential[]>("/credentials");
      setCredentials(entries);
      setSelected(entries.length ? "" : "machine-only:");
      setEditing(true);
    } catch (err) {
      setError((err as Error).message);
    } finally { setBusy(false); }
  }

  async function change(suffix: string, method: string, body?: object) {
    setBusy(true);
    setError("");
    sequence.current++;
    try {
      const updated = await api<Policy>(endpoint + suffix, method, body, { "If-Match": id });
      sequence.current++;
      setPolicy(updated);
      return true;
    } catch (e) {
      setError((e as Error).message);
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    if (busy || (!shared && selected !== "machine-only:")) return;
    const form = e.currentTarget;
    const fields = new FormData(form);
    const get = (k: string) => String(fields.get(k) || "").trim();
    const host = shared?.host ?? get("host").toLowerCase();
    const grant = shared
      ? { credential: shared.name, credential_id: shared.id }
      : { header: get("header"), secret: String(fields.get("secret") || ""), guest_env: get("guest_env") };
    if (await change("/" + encodeURIComponent(host), "PUT", grant)) {
      form.reset();
      setEditing(false);
    }
  }

  return (
    <SteelPanel className="credentials-panel" label="Outbound credentials">
      <div className="credential-heading">
        <div>
          <h2><KeyRound size={16} aria-hidden="true" />Outbound credentials</h2>
          {policy && !policy.rules.length && <p>No credentials attached.</p>}
          {!policy && !refreshError && <p role="status">Loading grants…</p>}
        </div>
        <Button aria-label="Configure grant" aria-haspopup="dialog" aria-disabled={busy} onClick={openEditor}>
          <Plus size={14} aria-hidden="true" />Configure grant
        </Button>
      </div>
      {policy && policy.rules.length > 0 && (
        <div className="table-scroll" role="region" aria-label="Machine credential grants" tabIndex={0}>
          <table className="credential-table" aria-label="Outbound grants">
            <thead><tr>
              <th scope="col">Hostname</th><th scope="col">Credential</th><th scope="col">Header</th>
              <th scope="col">SSH variable</th><th scope="col">Guest token file</th><th scope="col"><span className="sr-only">Actions</span></th>
            </tr></thead>
            <tbody>{policy.rules.map(rule => (
              <tr key={rule.host}>
                <td><strong>{rule.host}</strong></td>
                <td>{rule.credential || "Machine-only"}</td><td><code>{rule.header}</code></td>
                <td>{rule.guest_env ? <code>{rule.guest_env}</code> : "Unset"}</td>
                <td><code>/etc/one/egress/{rule.host}.token</code></td>
                <td><button type="button" className="icon-button" disabled={busy}
                  aria-label={`Revoke grant for ${rule.host}`} title="Revoke grant"
                  onClick={() => void change("/" + encodeURIComponent(rule.host), "DELETE")}><Unlink size={15} /></button></td>
              </tr>
            ))}</tbody>
          </table>
        </div>
      )}
      {policy?.state === "pending" && <p className="panel-status" role="status">{running ? "Applying guest settings…" : "Guest settings will apply on next start."}</p>}
      {policy?.state === "error" && <p className="panel-status" role="status">Guest setup failed.
        <Button kind="ghost" disabled={busy} onClick={() => void change("/sync", "POST")}>Retry setup</Button></p>}
      {!editing && (error || refreshError) && <p className="panel-status" role="alert">{error || refreshError}</p>}

      {editing && <Modal title="Configure grant" subtitle={name} pending={busy} close={() => setEditing(false)}>
        <form className="credential-editor" onSubmit={save}>
          <label>Credential source
            <select required value={selected} onChange={e => setSelected(e.target.value)}>
              <option value="" disabled>Choose a credential</option>
              {credentials.map(c => <option key={c.id} value={c.name}>{c.name} · {c.host}</option>)}
              <option value="machine-only:">Machine-only credential</option>
            </select>
          </label>
          {shared && <dl className="grant-preview">
            <div><dt>Header</dt><dd><code>{shared.header}</code></dd></div>
            <div><dt>SSH variable</dt><dd><code>{shared.guest_env || "Unset"}</code></dd></div>
          </dl>}
          {selected === "machine-only:" && (
            <div className="credential-fields">
              <label>API hostname<input name="host" required placeholder="api.doppler.com" autoCapitalize="none" spellCheck={false} /></label>
              <label>Credential header<input name="header" required defaultValue="Authorization" autoCapitalize="none" spellCheck={false} /></label>
              <GuestEnvField hint={false} />
              <label>Upstream credential<input name="secret" type="password" required autoComplete="new-password" /></label>
            </div>
          )}
          <p className="form-hint">All processes on this machine can use the credential on every path at this host. Saving replaces any grant for that hostname. <Link href="/settings/">Manage shared credentials</Link></p>
          {error && <p className="alert error" role="alert">{error}</p>}
          <div className="modal-actions">
            <Button kind="ghost" type="button" disabled={busy} onClick={() => setEditing(false)}>Cancel</Button>
            <Button type="submit" disabled={busy || !selected}>{busy ? "Saving…" : "Save grant"}</Button>
          </div>
        </form>
      </Modal>}
    </SteelPanel>
  );
}
