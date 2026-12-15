"use client";

import { Plus, RotateCw, SquareTerminal, Trash2 } from "lucide-react";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { Button } from "../design-system/components";
import { SectionHead, SteelPanel } from "../design-system/composition";
import { api } from "./api";
import { Modal } from "./console-modal";

export type SharedCredential = { id: string; name: string; host: string; header: string; guest_env?: string; machines: string[] };
type Editor = { action: "create" } | { action: "environment" | "rotate" | "delete"; credential: SharedCredential };

const titles = { create: "Add credential", environment: "Guest environment", rotate: "Rotate credential", delete: "Delete credential" };
const submitLabels = { create: "Create credential", environment: "Save environment", rotate: "Save rotation", delete: "Confirm deletion" };

export function GuestEnvField({ value = "", hint = true }: { value?: string; hint?: boolean }) {
  return <label>SSH variable (optional)
    <input name="guest_env" placeholder="GITHUB_TOKEN" pattern="[A-Za-z_][A-Za-z0-9_]*" maxLength={128}
      defaultValue={value} autoComplete="off" autoCapitalize="none" spellCheck={false} />
    {hint && <small>New SSH sessions receive the machine’s placeholder under this name.</small>}
  </label>;
}

export function SharedCredentialsPanel({ guestGrants, onNotice }: { guestGrants: boolean; onNotice: (message: string) => void }) {
  const [entries, setEntries] = useState<SharedCredential[] | null>(null);
  const [editor, setEditor] = useState<Editor | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const heading = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let active = true;
    api<SharedCredential[]>("/credentials").then(
      data => { if (active) setEntries(data); },
      err => { if (active) setError(err.message); },
    );
    return () => { active = false; };
  }, [attempt]);

  function edit(next: Editor | null) {
    setError("");
    setEditor(next);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!editor || busy) return;
    const fields = new FormData(event.currentTarget);
    setBusy(true);
    setError("");
    try {
      if (editor.action === "create") {
        const created = await api<SharedCredential>("/credentials", "POST", {
          name: fields.get("name"), host: String(fields.get("host")).trim().toLowerCase(),
          header: fields.get("header"), secret: fields.get("secret"), guest_env: fields.get("guest_env"),
        }, {});
        setEntries(current => [...(current ?? []), created].sort((a, b) => a.name.localeCompare(b.name)));
        onNotice(guestGrants ? `Created ${created.name}. Attach it from a machine’s Outbound credentials panel.` : `Created ${created.name}.`);
      } else {
        const c = editor.credential;
        const path = "/credentials/" + encodeURIComponent(c.name);
        const headers = { "If-Match": c.id };
        if (editor.action === "delete") {
          await api(path, "DELETE", undefined, headers);
          setEntries(current => current?.filter(item => item.id !== c.id) ?? []);
          onNotice(`Deleted ${c.name}.`);
          requestAnimationFrame(() => heading.current?.querySelector("button")?.focus());
        } else if (editor.action === "environment") {
          const updated = await api<SharedCredential>(path, "PATCH", { guest_env: fields.get("guest_env") }, headers);
          setEntries(current => current?.map(item => item.id === c.id ? updated : item) ?? []);
          onNotice(`Saved guest environment for ${c.name}. Reconnect after guest sync.`);
        } else {
          await api(path, "PUT", { secret: fields.get("secret") }, headers);
          onNotice(`Rotated ${c.name}. New requests use the updated value.`);
        }
      }
      setAttempt(n => n + 1);
      setEditor(null);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return <SteelPanel className="credentials-panel" label="Shared outbound credentials">
    <div ref={heading}>
      <SectionHead number="03" title="Shared outbound credentials">
        <Button disabled={!entries} aria-label="Add credential" onClick={() => edit({ action: "create" })}>
          <Plus size={14} aria-hidden="true" /><span>Add<span className="credential-add-suffix"> credential</span></span>
        </Button>
      </SectionHead>
    </div>
    {entries?.length === 0 && <p className="section-description">No shared credentials yet.</p>}
    {entries === null && !error && <p className="section-description" role="status">Loading credentials…</p>}
    {!guestGrants && <p className="section-description">Machine grants require an Incus, Firecracker, or QEMU host.</p>}
    {entries && entries.length > 0 && <div className="table-scroll" tabIndex={0} role="region" aria-label="Credential list">
      <table className="credential-table" aria-label="Shared credentials">
        <thead><tr>
          <th scope="col">Credential</th><th scope="col">Hostname</th><th scope="col">Header</th><th scope="col">SSH variable</th>
          <th scope="col">Machines</th><th scope="col"><span className="sr-only">Actions</span></th>
        </tr></thead>
        <tbody>{entries.map(c => <tr key={c.id}>
          <td><strong>{c.name}</strong></td>
          <td><code>{c.host}</code></td>
          <td><code>{c.header}</code></td>
          <td>{c.guest_env ? <code>{c.guest_env}</code> : "Unset"}</td>
          <td>{c.machines.length
            ? c.machines.map((name, i) => <span key={name}>{i > 0 && ", "}<a href={`/machines/${encodeURIComponent(name)}/`}>{name}</a></span>)
            : "Unassigned"}</td>
          <td><div className="credential-tools" role="group" aria-label={`Actions for ${c.name}`}>
            <button className="icon-button" type="button" title="Edit guest environment" aria-label={`Edit environment for ${c.name}`} onClick={() => edit({ action: "environment", credential: c })}><SquareTerminal size={15} /></button>
            <button className="icon-button" type="button" title="Rotate credential" aria-label={`Rotate ${c.name}`} onClick={() => edit({ action: "rotate", credential: c })}><RotateCw size={15} /></button>
            <button className="icon-button" type="button" disabled={c.machines.length > 0} title={c.machines.length ? "Revoke machine grants before deleting" : "Delete credential"}
              aria-label={`Delete ${c.name}`} onClick={() => edit({ action: "delete", credential: c })}><Trash2 size={15} /></button>
          </div></td>
        </tr>)}</tbody>
      </table>
    </div>}
    {!editor && error && <div className="credential-load-error" role="alert">{error}
      <Button kind="ghost" onClick={() => { setError(""); setAttempt(n => n + 1); }}>Retry</Button>
    </div>}

    {editor && <Modal title={titles[editor.action]} pending={busy} close={() => edit(null)}
      subtitle={editor.action === "create" ? undefined : `${editor.credential.name} · ${editor.credential.host}`}>
      <form onSubmit={submit} className="credential-editor">
        {editor.action === "create" && <div className="credential-fields">
          <label>Credential name<input required name="name" pattern="[a-z0-9]([a-z0-9\-]{0,61}[a-z0-9])?" maxLength={63} placeholder="github-reader" /></label>
          <label>API hostname<input required name="host" placeholder="api.github.com" autoCapitalize="none" spellCheck={false} /></label>
          <label>Credential header<input required name="header" defaultValue="Authorization" autoCapitalize="none" spellCheck={false} /></label>
          <GuestEnvField hint={false} />
        </div>}
        {editor.action === "environment" && <GuestEnvField value={editor.credential.guest_env} />}
        {(editor.action === "create" || editor.action === "rotate") && <label>{editor.action === "rotate" ? "New credential value" : "Credential value"}
          <input required name="secret" type="password" maxLength={8192} autoComplete="new-password" />
        </label>}
        {editor.action === "delete" && <p>This permanently removes the stored credential.</p>}
        {editor.action === "rotate" && editor.credential.machines.length > 0 && <p>Attached machines will use the new value on their next request.</p>}
        {error && <p className="alert error" role="alert">{error}</p>}
        <div className="modal-actions">
          <Button kind="ghost" type="button" disabled={busy} onClick={() => edit(null)}>Cancel</Button>
          <Button kind={editor.action === "delete" ? "danger" : "silver"} type="submit" disabled={busy}>
            {submitLabels[editor.action]}
          </Button>
        </div>
      </form>
    </Modal>}
  </SteelPanel>;
}
