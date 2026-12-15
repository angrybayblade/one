"use client";

import { useEffect, useState, type FormEvent } from "react";
import Link from "next/link";
import { Button } from "../design-system/components";
import { api } from "./api";

type Method = "totp" | "passkey" | "recovery";
type Change = { action: "add" | "regenerate" | "remove-totp" | "remove-passkey"; target?: string };
type Flow = { mode: "claim" | "login" | "reset" | "verify" | "add"; change_id: string; totp: boolean; passkeys: number; recovery: boolean };
type Verified = Flow | { recovery_codes?: string[] };
export type OwnerSession = {
  authenticated: boolean;
  needs_setup: boolean;
  claim_available?: boolean;
  password_configured?: boolean;
  totp?: boolean;
  passkeys?: number;
  passkey_ids?: string[];
  passkey_last_used?: Record<string, string>;
  recovery_remaining?: number;
  demo: boolean;
};

async function checkPasskey(enroll: boolean, headers?: Record<string, string>) {
  if (!window.PublicKeyCredential?.parseCreationOptionsFromJSON || !navigator.credentials) {
    throw new Error("Use a current browser on the dashboard’s HTTPS address or choose an authenticator app.");
  }
  const start = "/mfa/passkey/start";
  let credential: Credential | null;
  if (enroll) {
    const options = await api<{ publicKey: PublicKeyCredentialCreationOptionsJSON }>(start, "POST", undefined, headers);
    credential = await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options.publicKey) });
  } else {
    const options = await api<{ publicKey: PublicKeyCredentialRequestOptionsJSON }>(start, "POST", undefined, headers);
    credential = await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options.publicKey) });
  }
  if (!(credential instanceof PublicKeyCredential)) throw new Error("The passkey request was canceled. Try again when ready.");
  return api<Verified>("/mfa/passkey/finish", "POST", credential.toJSON(), headers);
}

export function OwnerAuth({ session, claimPage = false, manage = false, onDone }: {
  session: OwnerSession; claimPage?: boolean; manage?: boolean; onDone: () => Promise<void>;
}) {
  const [claim, setClaim] = useState("");
  const [flow, setFlow] = useState<Flow>();
  const [method, setMethod] = useState<Method>();
  const [setup, setSetup] = useState<{ secret: string; qr: string }>();
  const [codes, setCodes] = useState<string[]>();
  const [change, setChange] = useState<Change>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    if (!claimPage || !location.hash) return;
    const token = location.hash.slice(1);
    history.replaceState(history.state, "", location.pathname + location.search);
    if (/^(reset-)?[a-f0-9]{64}$/.test(token)) setClaim(token);
    else setError("This claim link is incomplete. Open the full URL from your terminal.");
  }, [claimPage]);

  const run = async (action: () => Promise<void>) => {
    setBusy(true);
    setError("");
    try { await action(); }
    catch (e) { setError(e instanceof Error ? e.message : "Verification failed. Try again."); }
    finally { setBusy(false); }
  };
  function submit(e: FormEvent<HTMLFormElement>, action: (data: FormData) => Promise<void>) {
    e.preventDefault();
    const data = new FormData(e.currentTarget);
    void run(() => action(data));
  }
  function reset() {
    setFlow(undefined); setMethod(undefined); setSetup(undefined); setChange(undefined); setCodes(undefined); setError("");
  }
  async function finish(result: Verified) {
    if ("mode" in result) {
      setFlow(result);
      setMethod(undefined);
      setSetup(undefined);
      // Verification can consume a recovery code even if enrollment is canceled.
      await onDone();
      return;
    }
    if (result.recovery_codes?.length) { setCodes(result.recovery_codes); return; }
    await onDone();
    reset();
  }
  const headers = flow?.change_id ? { "X-One-Change": flow.change_id } : undefined;
  const enroll = flow?.mode === "claim" || flow?.mode === "reset" || flow?.mode === "add";
  async function choose(choice: Method) {
    setMethod(choice);
    setSetup(undefined);
    if (choice === "passkey") { await finish(await checkPasskey(enroll, headers)); return; }
    if (choice === "totp" && enroll) setSetup(await api("/mfa/totp/start", "POST", undefined, headers));
  }

  if (manage && !change) {
    const canRemove = (session.passkeys ?? 0) + Number(!!session.totp) > 1;
    return <div className="owner-auth factor-list">
      <div className="factor-summary">
        <div>
          <h3>Second factors</h3>
          <p>{canRemove ? "Verify an existing method to make changes." : "Add a backup before removing your only sign-in method."}</p>
        </div>
        <Button kind="dark" onClick={() => setChange({ action: "add" })}>Set up a factor</Button>
      </div>
      {session.totp && <div className="factor-row">
        <span>Authenticator app</span>
        <Button kind="ghost" disabled={!canRemove} aria-label="Remove authenticator app" onClick={() => setChange({ action: "remove-totp" })}>Remove</Button>
      </div>}
      {session.passkey_ids?.map(id => {
        const last = session.passkey_last_used?.[id];
        return <div className="factor-row" key={id}>
          <span>Passkey <code>{id.slice(0, 8)}</code>{last && <small>Last used {new Date(last).toLocaleString()}</small>}</span>
          <Button kind="ghost" disabled={!canRemove} aria-label={`Remove passkey ${id.slice(0, 8)}`} onClick={() => setChange({ action: "remove-passkey", target: id })}>Remove</Button>
        </div>;
      })}
      <div className="factor-row">
        <span>Recovery codes <small>{session.recovery_remaining ?? 0} remaining</small></span>
        <Button kind="ghost" aria-label="Regenerate recovery codes" onClick={() => setChange({ action: "regenerate" })}>Regenerate</Button>
      </div>
    </div>;
  }

  const claiming = !manage && (claimPage || session.needs_setup);
  const recovering = claim.startsWith("reset-");
  const fresh = claiming && (recovering || !session.password_configured);
  const action = change && ({
    add: "Set up a factor",
    "remove-totp": "Remove authenticator app",
    "remove-passkey": `Remove passkey ${change.target?.slice(0, 8)}`,
    regenerate: "Regenerate recovery codes",
  })[change.action];
  const heading = codes ? "Save your recovery codes" : enroll ? "Set up a second factor" :
    action ?? (flow ? "Verify your sign-in" : recovering ? "Reset owner access" : claiming ? "Claim your dashboard" : "Sign in to One");

  return <div className="owner-auth">
    {manage ? <h3>{heading}</h3> : <h2>{heading}</h2>}
    {codes ? <>
      {recovering && <p>Owner access was reset. Sign in again after saving your codes.</p>}
      <p>Store these codes in your password manager. Each can be used once after your password if you lose your second factor.</p>
      <ul className="recovery-codes" aria-label="Recovery codes">{codes.map(c => <li key={c}><code>{c}</code></li>)}</ul>
      <Button disabled={busy} onClick={() => run(async () => {
        if (recovering) { window.location.replace("/machines/"); return; }
        await onDone();
        reset();
      })}>I’ve saved my codes</Button>
    </> : flow ? <>
      <p>{enroll ? (flow.totp ? "Your current authenticator stays active until you verify its replacement." : "Use a passkey on your device or link an authenticator app.") :
        manage ? "Verify an existing factor to confirm this change. A recovery code is used immediately." : "Choose a verification method to continue."}</p>
      <div className="factor-options">
        {(enroll || flow.totp) && <Button kind="dark" disabled={busy} onClick={() => run(() => choose("totp"))}>{enroll && flow.totp ? "Replace authenticator" : "Authenticator app"}</Button>}
        {(enroll || flow.passkeys > 0) && <Button kind="dark" disabled={busy} onClick={() => run(() => choose("passkey"))}>{flow.mode === "add" ? "Add a passkey" : "Use a passkey"}</Button>}
        {!enroll && flow.recovery && <Button kind="ghost" disabled={busy} onClick={() => run(() => choose("recovery"))}>Recovery code</Button>}
      </div>
      {setup && <div className="factor-setup">
        <img width="152" height="152" src={setup.qr} alt="Authenticator setup QR code" />
        <p>Scan with your authenticator or enter this setup key manually.</p>
        <code aria-label="Authenticator setup key">{setup.secret}</code>
      </div>}
      {(method === "recovery" || (method === "totp" && (!enroll || setup))) && <form key={method} onSubmit={e => submit(e, async data => {
        await finish(await api<Verified>(`/mfa/${method}/finish`, "POST", { code: data.get("code") }, headers));
      })}>
        {method === "totp" && !enroll && <p>Wait for a new code if you just used one.</p>}
        <label>{method === "totp" ? "6-digit code" : "Single-use recovery code"}
          <input name="code" required autoFocus autoComplete="one-time-code" inputMode={method === "totp" ? "numeric" : "text"}
            pattern={method === "totp" ? "[0-9]{6}" : undefined} maxLength={method === "totp" ? 6 : 26} />
        </label>
        <Button disabled={busy}>Verify</Button>
      </form>}
      <button className="text-button" disabled={busy} onClick={reset}>{manage ? "Cancel" : "Start again"}</button>
    </> : claiming && (!claim || (!recovering && !session.claim_available)) ? <p>{session.claim_available ?
      "Open the owner claim URL printed by the installer. If you already opened it, reopen the original URL from your terminal." :
      "This dashboard has already been claimed."} {session.claim_available ? null : <a href="/machines/">Open dashboard</a>}</p> : <>
      {change && <p>{change.action === "regenerate" ? "Verifying a factor will invalidate all previous codes and issue eight new ones." :
        change.action === "add" ? "Confirm your password and an existing factor to add a passkey or replace your authenticator." :
        "Once you verify a factor, the selected method will no longer work for sign-in."}</p>}
      {claiming && <p>{recovering ? "Choose a new password and set up a new factor. Completing setup replaces all factors and recovery codes, signs out all browsers and revokes CLI and API tokens. SSH keys stay authorized." : fresh ? "Choose an owner password, then verify a second factor." : "Enter your existing owner password, then enroll a second factor."}</p>}
      <form onSubmit={e => submit(e, async data => {
        const password = String(data.get("password") ?? "");
        if (fresh && (Array.from(password).length < 12 || new TextEncoder().encode(password).length > 72)) throw new Error("Use at least 12 characters and at most 72 UTF-8 bytes.");
        if (fresh && password !== data.get("confirm")) throw new Error("The passwords do not match.");
        const path = manage ? "/factors" : claiming ? "/setup" : "/login";
        setFlow(await api<Flow>(path, "POST", claiming ? { token: claim, password } : { password, ...change }));
      })}>
        <label>{fresh ? "Create password" : manage ? "Confirm owner password" : "Password"}
          <input type="password" name="password" required autoComplete={fresh ? "new-password" : "current-password"} minLength={fresh ? 12 : 1} maxLength={72} />
        </label>
        {fresh && <><p>Use at least 12 characters and at most 72 UTF-8 bytes.</p>
          <label>Confirm password<input type="password" name="confirm" required autoComplete="new-password" maxLength={72} /></label></>}
        <div className="factor-options"><Button disabled={busy}>{manage || claiming ? "Continue" : "Sign in"}</Button>
          {manage && <Button type="button" kind="ghost" disabled={busy} onClick={reset}>Cancel</Button>}</div>
      </form>
    </>}
    {!claiming && !manage && <Link className="text-button" href="/docs/self-host/owner/">Need help recovering access?</Link>}
    {error && <p className="alert error" role="alert">{error}</p>}
  </div>;
}
