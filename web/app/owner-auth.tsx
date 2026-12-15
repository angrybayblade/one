"use client";

import { useEffect, useState, type FormEvent } from "react";
import { Button } from "../design-system/components";
import { api } from "./api";

type Method = "totp" | "passkey" | "recovery";
type Flow = { mode: "claim" | "login" | "add"; totp: boolean; passkeys: number; recovery: boolean };
type Verified = { recovery_codes?: string[] };
export type OwnerSession = {
  authenticated: boolean;
  needs_setup: boolean;
  claim_available?: boolean;
  password_configured?: boolean;
  totp?: boolean;
  passkeys?: number;
  demo: boolean;
};

async function checkPasskey(enroll: boolean) {
  if (!window.PublicKeyCredential?.parseCreationOptionsFromJSON || !navigator.credentials) {
    throw new Error("Use a current browser on the dashboard’s HTTPS address or choose an authenticator app.");
  }
  const start = "/mfa/passkey/start";
  let credential: Credential | null;
  if (enroll) {
    const options = await api<{ publicKey: PublicKeyCredentialCreationOptionsJSON }>(start, "POST");
    credential = await navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options.publicKey) });
  } else {
    const options = await api<{ publicKey: PublicKeyCredentialRequestOptionsJSON }>(start, "POST");
    credential = await navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options.publicKey) });
  }
  if (!(credential instanceof PublicKeyCredential)) throw new Error("The passkey request was canceled. Try again when ready.");
  return api<Verified>("/mfa/passkey/finish", "POST", credential.toJSON());
}

export function OwnerAuth({ session, claimPage = false, manage = false, onDone }: {
  session: OwnerSession; claimPage?: boolean; manage?: boolean; onDone: () => Promise<void>;
}) {
  const [claim, setClaim] = useState("");
  const [flow, setFlow] = useState<Flow>();
  const [method, setMethod] = useState<Method>();
  const [setup, setSetup] = useState<{ secret: string; qr: string }>();
  const [codes, setCodes] = useState<string[]>();
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  useEffect(() => {
    if (!claimPage || !location.hash) return;
    const token = location.hash.slice(1);
    history.replaceState(history.state, "", location.pathname + location.search);
    if (/^[a-f0-9]{64}$/.test(token)) setClaim(token);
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
    setFlow(undefined); setMethod(undefined); setSetup(undefined); setEditing(false); setError("");
  }
  async function finish(result: Verified) {
    if (result.recovery_codes?.length) { setCodes(result.recovery_codes); return; }
    await onDone();
    reset();
  }
  async function choose(choice: Method) {
    setMethod(choice);
    setSetup(undefined);
    if (choice === "passkey") { await finish(await checkPasskey(flow?.mode !== "login")); return; }
    if (choice === "totp" && flow?.mode !== "login") setSetup(await api("/mfa/totp/start", "POST"));
  }

  if (manage && !editing) {
    return <div className="owner-auth factor-summary">
      <div>
        <h3>Second factors</h3>
        <p>{session.totp ? "Authenticator app enrolled" : "No authenticator app"} · {session.passkeys ?? 0} passkey{session.passkeys === 1 ? "" : "s"}</p>
      </div>
      <Button kind="dark" onClick={() => setEditing(true)}>Set up a factor</Button>
    </div>;
  }

  const claiming = !manage && (claimPage || session.needs_setup);
  const fresh = claiming && !session.password_configured;
  const enroll = flow?.mode !== "login";
  const heading = codes ? "Save your recovery codes" : flow ? (enroll ? "Set up a second factor" : "Verify your sign-in") :
    manage ? "Second factors" : claiming ? "Claim your dashboard" : "Sign in to One";

  return <div className="owner-auth">
    {manage ? <h3>{heading}</h3> : <h2>{heading}</h2>}
    {codes ? <>
      <p>Store these codes in your password manager. Each can be used once after your password if you lose your second factor.</p>
      <ul className="recovery-codes" aria-label="Recovery codes">{codes.map(c => <li key={c}><code>{c}</code></li>)}</ul>
      <Button disabled={busy} onClick={() => run(onDone)}>I’ve saved my codes</Button>
    </> : flow ? <>
      <p>{enroll ? "Use a passkey on your device or link an authenticator app." : "Choose a verification method to continue."}</p>
      <div className="factor-options">
        {(enroll || flow.totp) && <Button kind="dark" disabled={busy} onClick={() => run(() => choose("totp"))}>Authenticator app</Button>}
        {(enroll || flow.passkeys > 0) && <Button kind="dark" disabled={busy} onClick={() => run(() => choose("passkey"))}>Use a passkey</Button>}
        {!enroll && flow.recovery && <Button kind="ghost" disabled={busy} onClick={() => run(() => choose("recovery"))}>Recovery code</Button>}
      </div>
      {setup && <div className="factor-setup">
        <img width="152" height="152" src={setup.qr} alt="Authenticator setup QR code" />
        <p>Scan with your authenticator or enter this setup key manually.</p>
        <code aria-label="Authenticator setup key">{setup.secret}</code>
      </div>}
      {(method === "recovery" || (method === "totp" && (!enroll || setup))) && <form key={method} onSubmit={e => submit(e, async data => {
        await finish(await api<Verified>(`/mfa/${method}/finish`, "POST", { code: data.get("code") }));
      })}>
        <label>{method === "totp" ? "6-digit code" : "Single-use recovery code"}
          <input name="code" required autoFocus autoComplete="one-time-code" inputMode={method === "totp" ? "numeric" : "text"}
            pattern={method === "totp" ? "[0-9]{6}" : undefined} maxLength={method === "totp" ? 6 : 26} />
        </label>
        <Button disabled={busy}>Verify</Button>
      </form>}
      <button className="text-button" disabled={busy} onClick={reset}>{manage ? "Cancel" : "Start again"}</button>
    </> : claiming && (!claim || !session.claim_available) ? <p>{session.claim_available ?
      "Open the owner claim URL printed by the installer. If you already opened it, reopen the original URL from your terminal." :
      "This dashboard has already been claimed."} {session.claim_available ? null : <a href="/machines/">Open dashboard</a>}</p> : <>
      {manage && <p>Confirm your owner password to add a passkey or replace your authenticator app.</p>}
      {claiming && <p>{fresh ? "Choose an owner password, then verify a second factor." : "Enter your existing owner password, then enroll a second factor."}</p>}
      <form onSubmit={e => submit(e, async data => {
        const password = String(data.get("password") ?? "");
        if (fresh && (Array.from(password).length < 12 || new TextEncoder().encode(password).length > 72)) throw new Error("Use at least 12 characters and at most 72 UTF-8 bytes.");
        if (fresh && password !== data.get("confirm")) throw new Error("The passwords do not match.");
        const path = manage ? "/factors" : claiming ? "/setup" : "/login";
        setFlow(await api<Flow>(path, "POST", claiming ? { token: claim, password } : { password }));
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
    {error && <p className="alert error" role="alert">{error}</p>}
  </div>;
}
