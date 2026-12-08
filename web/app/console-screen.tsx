"use client";

import {
  createContext,
  useContext,
  Suspense,
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import Link from "next/link";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import {
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Box,
  Check,
  ChevronRight,
  Clipboard,
  Code2,
  Cpu,
  ExternalLink,
  Globe2,
  HardDrive,
  KeyRound,
  Layers3,
  Loader2,
  LockKeyhole,
  LogOut,
  MemoryStick,
  ArrowLeft,
  Network,
  Palette,
  Plus,
  RefreshCw,
  Search,
  Server,
  ShieldCheck,
  Terminal,
  Trash2,
  X,
  Zap,
} from "lucide-react";

import {
  AppDesignSystem,
  AppearanceControl,
  Button,
  LogoMark,
} from "../design-system/components";

import {
  PageHeading,
  ResourceStrip,
  StatusLight,
  SteelPanel,
} from "../design-system/composition";

const views = {
  machines: {
    title: "Machines",
    description:
      "Create machines, connect over SSH, and manage their resources.",
  },
  network: {
    title: "Network",
    description:
      "Manage app URLs, guest ports, and who can reach each machine.",
  },
  activity: {
    title: "Activity",
    description: "Track fleet operations and review their results.",
  },
  settings: {
    title: "Settings",
    description: "Manage device access, API tokens, and host settings.",
  },
};

type Resources = { cpu: number; memory_mib: number; disk_gib: number };
type VM = {
  id: string;
  name: string;
  state: string;
  desired_state: string;
  resources: Resources;
  ssh_port: number;
  private_ip: string;
  ssh_command: string;
  http_port: number;
  visibility: string;
  url: string;
  error?: string;
  access_status?: string;
  access_error?: string;
  created_at: string;
};
type Operation = {
  id: string;
  vm: string;
  action: string;
  status: string;
  error?: string;
  created_at: string;
};
type Key = {
  id: string;
  name: string;
  public_key: string;
  fingerprint?: string;
};
type Token = { id: string; name: string; expires: string };
type Host = {
  version: string;
  provider: string;
  provider_label: string;
  provider_docs: string;
  resize_mode: "" | "stopped" | "online";
  domain: string;
  public_ip: string;
  demo: boolean;
  local_development?: boolean;
  error: string;
  capacity: {
    total: Resources;
    reserved: Resources;
    allocated: Resources;
    free_disk_gib: number;
  };
};
type Session = { authenticated: boolean; needs_setup: boolean; demo: boolean };
type Tab = "machines" | "network" | "activity" | "settings";
async function api<T>(
  path: string,
  method = "GET",
  body?: unknown,
): Promise<T> {
  const r = await fetch("/api/v1" + path, {
    method,
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await r.json();
  if (!r.ok) {
    if (r.status === 401 && path !== "/login" && path !== "/setup")
      window.dispatchEvent(new Event("one-session-expired"));
    throw new Error(data.error || "Request failed");
  }
  return data;
}
const size = (m: number) =>
  m >= 1024 ? `${Number((m / 1024).toFixed(1))} GiB` : `${m} MiB`;
const date = (d: string) =>
  new Date(d).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  });
const busy = (ops: Operation[], name: string) =>
  ops.some((o) => o.vm === name && ["pending", "running"].includes(o.status));

function Copy({ value, label = "Copy" }: { value: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      className="icon-button"
      title={copied ? "Copied" : label}
      aria-label={copied ? "Copied" : label}
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(value);
          setCopied(true);
          setTimeout(() => setCopied(false), 1600);
        } catch {
          window.prompt("Copy this value", value);
        }
      }}
    >
      {copied ? <Check size={15} /> : <Clipboard size={15} />}
    </button>
  );
}
function AppLink({ vm }: { vm: VM }) {
  if (vm.visibility === "disabled")
    return <span className="muted">App access is disabled</span>;
  if (vm.state !== "running")
    return <span className="muted">Available when running</span>;
  return (
    <a
      href={vm.url}
      target="_blank"
      rel="noreferrer"
      aria-label={`Open app for ${vm.name}`}
    >
      {vm.url}
      <ExternalLink size={13} />
    </a>
  );
}

type AppRoute = Pick<VM, "http_port" | "visibility">;

function AppRouteForm({
  vm,
  disabled,
  onSave,
  className,
  children,
}: {
  vm: VM;
  disabled: boolean;
  onSave: (vm: VM, route: AppRoute) => Promise<boolean>;
  className: string;
  children?: ReactNode;
}) {
  // Untouched fields follow fleet refreshes while the user edits the other field.
  const [portDraft, setPortDraft] = useState<string | null>(null);
  const [visibilityDraft, setVisibilityDraft] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const port = portDraft ?? String(vm.http_port);
  const visibility = visibilityDraft ?? vm.visibility;
  const portNumber = Number(port);
  const valid =
    Number.isInteger(portNumber) && portNumber >= 1 && portNumber <= 65535;
  const changed = portNumber !== vm.http_port || visibility !== vm.visibility;
  const canSave = valid && changed && !disabled && !saving;

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canSave) return;
    setSaving(true);
    try {
      if (await onSave(vm, { http_port: portNumber, visibility })) {
        setPortDraft(null);
        setVisibilityDraft(null);
      }
    } finally {
      setSaving(false);
    }
  }

  return (
    <form
      className={className}
      aria-label={`App route for ${vm.name}`}
      onSubmit={submit}
    >
      {children}
      <label>
        Guest port
        <input
          name="port"
          type="number"
          min={1}
          max={65535}
          required
          disabled={saving}
          value={port}
          onChange={(e) =>
            setPortDraft(
              e.target.value === String(vm.http_port) ? null : e.target.value,
            )
          }
        />
      </label>
      <label>
        Visibility
        <select
          name="visibility"
          disabled={saving}
          value={visibility}
          onChange={(e) =>
            setVisibilityDraft(
              e.target.value === vm.visibility ? null : e.target.value,
            )
          }
        >
          <option value="private">Private · owner only</option>
          <option value="public">Public · anyone</option>
          <option value="disabled">Disabled</option>
        </select>
      </label>
      <Button kind="dark" type="submit" disabled={!canSave}>
        {saving ? "Saving…" : "Save route"}
      </Button>
    </form>
  );
}

function Badge({ state }: { state: string }) {
  const tone = ["running", "succeeded"].includes(state)
    ? "green"
    : ["pending", "creating", "updating"].includes(state)
      ? "amber"
      : ["error", "failed", "missing"].includes(state)
        ? "red"
        : "neutral";
  return <StatusLight state={tone}>{state}</StatusLight>;
}
function Modal({
  title,
  subtitle,
  children,
  close,
  pending = false,
}: {
  title: string;
  subtitle?: string;
  children: ReactNode;
  close: () => void;
  pending?: boolean;
}) {
  const panel = useRef<HTMLElement>(null);
  const dismiss = useRef(close);
  const working = useRef(pending);
  dismiss.current = close;
  working.current = pending;
  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    const background = Array.from(
      document.querySelectorAll<HTMLElement>(".app-shell > :not(.overlay)"),
    );
    const overflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    background.forEach((el) => {
      el.inert = true;
    });
    const focusable = () =>
      Array.from(
        panel.current?.querySelectorAll<HTMLElement>(
          'button:not(:disabled), input:not(:disabled), textarea:not(:disabled), select:not(:disabled), a[href], [tabindex="0"]',
        ) || [],
      ).filter((el) => el.getClientRects().length > 0);
    const firstInput =
      panel.current?.querySelector<HTMLElement>("input, textarea");
    (
      firstInput ||
      panel.current?.querySelector<HTMLElement>(".modal-actions button") ||
      panel.current
    )?.focus();
    const handler = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        if (!working.current) dismiss.current();
      }
      if (e.key === "Tab") {
        const items = focusable();
        const first = items[0],
          last = items[items.length - 1];
        if (!first) {
          e.preventDefault();
          panel.current?.focus();
        } else if (
          e.shiftKey &&
          (document.activeElement === first ||
            document.activeElement === panel.current)
        ) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    };
    document.addEventListener("keydown", handler);
    return () => {
      document.removeEventListener("keydown", handler);
      document.body.style.overflow = overflow;
      background.forEach((el) => {
        el.inert = false;
      });
      if (previous?.isConnected) previous.focus();
    };
  }, []);
  return (
    <div className="overlay" onClick={() => !pending && close()}>
      <section
        ref={panel}
        tabIndex={-1}
        aria-busy={pending}
        className="modal"
        data-steel="control"
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onClick={(e) => e.stopPropagation()}
      >
        <header>
          <div>
            <h2>{title}</h2>
            {subtitle && <p>{subtitle}</p>}
          </div>
          <button
            className="icon-button"
            disabled={pending}
            aria-label="Close dialog"
            onClick={close}
          >
            <X size={19} />
          </button>
        </header>
        {children}
      </section>
    </div>
  );
}
function ResourceFields({
  value,
  onChange,
  minimumDisk = 10,
}: {
  minimumDisk?: number;
  value: Resources;
  onChange: (r: Resources) => void;
}) {
  return (
    <div className="resource-fields">
      <label>
        vCPU
        <input
          type="number"
          required
          min={1}
          max={1024}
          value={value.cpu}
          onChange={(e) => onChange({ ...value, cpu: Number(e.target.value) })}
        />
      </label>
      <label>
        Memory · MiB
        <input
          type="number"
          required
          min={512}
          step={256}
          value={value.memory_mib}
          onChange={(e) =>
            onChange({ ...value, memory_mib: Number(e.target.value) })
          }
        />
      </label>
      <label>
        Disk · GiB
        <input
          type="number"
          required
          min={minimumDisk}
          value={value.disk_gib}
          onChange={(e) =>
            onChange({ ...value, disk_gib: Number(e.target.value) })
          }
        />
      </label>
    </div>
  );
}

function DeviceApproval({ code, done }: { code: string; done: () => void }) {
  const [device, setDevice] = useState<{
    name: string;
    fingerprint: string;
    status: string;
    expires: string;
  } | null>(null);
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  const [matches, setMatches] = useState(false);
  const [expired, setExpired] = useState(false);
  useEffect(() => {
    if (!/^[A-F0-9]{4}-[A-F0-9]{4}$/.test(code)) {
      setError("Open the approval link printed by one login.");
      return;
    }
    let active = true;
    api<{ name: string; fingerprint: string; status: string; expires: string }>(
      `/device/request?code=${encodeURIComponent(code)}`,
    )
      .then((value) => {
        if (active) setDevice(value);
      })
      .catch((e) => {
        if (active) setError(e.message);
      });
    return () => {
      active = false;
    };
  }, [code]);
  useEffect(() => {
    if (!device || device.status !== "pending") return;
    const timeout = setTimeout(
      () => {
        setExpired(true);
        setError(
          "This request has expired. Run one login again to get a new code.",
        );
      },
      Math.max(0, Date.parse(device.expires) - Date.now()),
    );
    return () => clearTimeout(timeout);
  }, [device]);
  const decide = async (approve: boolean) => {
    setWorking(true);
    setError("");
    try {
      const result = await api<{ status: string }>("/device/approve", "POST", {
        user_code: code,
        approve,
      });
      setDevice((current) => current && { ...current, status: result.status });
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setWorking(false);
    }
  };
  const decided = device?.status === "approved" || device?.status === "denied";
  return (
    <main className="device-shell">
      <section
        className="device-panel"
        data-steel="graphite"
        aria-busy={working}
      >
        <Link className="brand" href="/machines/" aria-label="One home">
          <LogoMark />
          one<span className="wordmark-dot">.</span>
        </Link>
        <span className="eyebrow">OWNER APPROVAL</span>
        <h1>
          {device?.status === "approved"
            ? "Computer connected."
            : device?.status === "denied"
              ? "Request denied."
              : "Connect your computer."}
        </h1>
        {error && (
          <div className="alert error" role="alert">
            {error}
          </div>
        )}
        {!device && !error && (
          <p role="status">
            <Loader2 size={18} className="spin" /> Loading device request…
          </p>
        )}
        {device && !decided && (
          <>
            <p>
              <strong>{device.name}</strong> is requesting access to your
              personal cloud.
            </p>
            <span className="field-label">CONFIRMATION CODE</span>
            <div className="device-code" aria-label="Confirmation code">
              {code}
            </div>
            {device.fingerprint && (
              <>
                <span className="field-label">SSH KEY FINGERPRINT</span>
                <code className="device-fingerprint">{device.fingerprint}</code>
              </>
            )}
            <p className="muted small">
              Approving grants this computer control of your fleet
              {device.fingerprint ? " and SSH access to your machines" : ""}.
              Your private key stays on that computer.
            </p>
            <label className="device-confirm">
              <input
                type="checkbox"
                checked={matches}
                onChange={(e) => setMatches(e.target.checked)}
              />{" "}
              I’m running one login and this code matches my terminal.
            </label>
            <div className="modal-actions">
              <Button
                kind="dark"
                disabled={working || expired}
                onClick={() => decide(false)}
              >
                Deny
              </Button>
              <Button
                disabled={!matches || working || expired}
                onClick={() => decide(true)}
              >
                {working && <Loader2 size={15} className="spin" />}Approve
                computer
              </Button>
            </div>
          </>
        )}
        {decided && (
          <p role="status">
            {device?.status === "approved"
              ? "Return to your terminal. Your CLI will finish signing in automatically."
              : "This request was denied. The CLI has not received access."}
          </p>
        )}
        {(decided || !!error) && (
          <Button kind="dark" onClick={done}>
            Back to machines
          </Button>
        )}
      </section>
    </main>
  );
}

function useFleetData() {
  const [session, setSession] = useState<Session | null>(null);
  const focusSearchOnOpen = useRef(false);
  const [vms, setVMs] = useState<VM[]>([]);
  const [host, setHost] = useState<Host | null>(null);
  const [ops, setOps] = useState<Operation[]>([]);
  const [keys, setKeys] = useState<Key[]>([]);
  const [tokens, setTokens] = useState<Token[]>([]);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    const expired = () => {
      setSession((current) => current && { ...current, authenticated: false });
      setError("Sign in again to continue.");
    };
    window.addEventListener("one-session-expired", expired);
    return () => window.removeEventListener("one-session-expired", expired);
  }, []);

  const [connectionError, setConnectionError] = useState("");
  const [refreshing, setRefreshing] = useState(false);
  const request = useRef<Promise<void> | null>(null);
  const load = useCallback(async () => {
    if (request.current) return request.current;
    setRefreshing(true);
    const work = async () => {
      try {
        const results = await Promise.all([
          api<VM[]>("/vms"),
          api<Host>("/host"),
          api<Operation[]>("/operations"),
          api<Key[]>("/keys"),
          api<Token[]>("/tokens"),
        ]);
        setVMs(results[0]);
        setHost(results[1]);
        setOps(results[2]);
        setKeys(results[3]);
        setTokens(results[4]);
        setConnectionError("");
      } catch (e) {
        setConnectionError((e as Error).message);
      } finally {
        setLoading(false);
        setRefreshing(false);
        request.current = null;
      }
    };
    request.current = work();
    return request.current;
  }, []);
  useEffect(() => {
    api<Session>("/session")
      .then(setSession)
      .catch((e) => setError(e.message));
  }, []);
  useEffect(() => {
    if (!session?.authenticated) return;
    let alive = true;
    const refresh = () =>
      load().catch((e) => {
        if (alive) setError(e.message);
      });
    refresh();
    const visibleRefresh = () => {
      if (!document.hidden) void refresh();
    };
    const t = setInterval(visibleRefresh, 3000);
    document.addEventListener("visibilitychange", visibleRefresh);
    return () => {
      alive = false;
      clearInterval(t);
      document.removeEventListener("visibilitychange", visibleRefresh);
    };
  }, [session?.authenticated, load]);
  return {
    session,
    setSession,
    vms,
    host,
    ops,
    setOps,
    keys,
    tokens,
    error,
    setError,
    loading,
    refreshing,
    load,
    connectionError,
    focusSearchOnOpen,
  };
}

const FleetContext = createContext<ReturnType<typeof useFleetData> | null>(
  null,
);

export function FleetLayout({ children }: { children: ReactNode }) {
  const fleet = useFleetData();
  return (
    <FleetContext.Provider value={fleet}>
      <AppDesignSystem>
        <Suspense
          fallback={
            <main className="boot">
              <LogoMark />
            </main>
          }
        >
          {children}
        </Suspense>
      </AppDesignSystem>
    </FleetContext.Provider>
  );
}

function machinePath(name: string) {
  return `/machines/${encodeURIComponent(name)}/`;
}

function networkPath(name: string) {
  return `/network/?machine=${encodeURIComponent(name)}`;
}

export function ConsoleScreen({ tab }: { tab: Tab | "machine" | "device" }) {
  const fleet = useContext(FleetContext);
  if (!fleet) throw new Error("Console route requires the fleet layout");
  const {
    session,
    setSession,
    vms,
    host,
    ops,
    setOps,
    keys,
    tokens,
    error,
    setError,
    loading,
    refreshing,
    load,
    connectionError,
    focusSearchOnOpen,
  } = fleet;
  const router = useRouter();
  const params = useSearchParams();
  const selected = params.get("machine");
  const searchInput = useRef<HTMLInputElement>(null);
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState("all");
  const [creating, setCreating] = useState(false);
  const pathname = usePathname();
  const slug = tab === "machine" ? pathname.split("/")[2] : "";
  useEffect(() => {
    if (
      tab === "machines" &&
      selected &&
      /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/.test(selected)
    ) {
      window.location.replace(machinePath(selected));
    }
  }, [tab, selected]);
  useEffect(() => {
    if (slug) document.title = `${slug} · One`;
  }, [slug]);
  const [resize, setResize] = useState<VM | null>(null);
  const [deleting, setDeleting] = useState<VM | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const [newToken, setNewToken] = useState("");
  useEffect(() => {
    const shortcut = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement;
      if (
        !session?.authenticated ||
        tab === "device" ||
        e.key !== "/" ||
        e.metaKey ||
        e.ctrlKey ||
        e.altKey ||
        target.closest(
          "input, textarea, select, [contenteditable], [role=dialog]",
        ) ||
        document.querySelector("[role=dialog]")
      )
        return;
      e.preventDefault();
      if (searchInput.current) searchInput.current.focus();
      else {
        focusSearchOnOpen.current = true;
        router.push("/machines/");
      }
    };
    document.addEventListener("keydown", shortcut);
    return () => document.removeEventListener("keydown", shortcut);
  }, [session?.authenticated, tab, router, focusSearchOnOpen]);
  useEffect(() => {
    if (
      tab === "machines" &&
      focusSearchOnOpen.current &&
      searchInput.current
    ) {
      focusSearchOnOpen.current = false;
      searchInput.current.focus();
    }
  }, [tab, session?.authenticated, focusSearchOnOpen]);
  const [notice, setNotice] = useState("");
  useEffect(() => {
    if (!notice) return;
    const t = setTimeout(() => setNotice(""), 5000);
    return () => clearTimeout(t);
  }, [notice]);
  const action = async (v: VM, kind: string, body: unknown = {}) => {
    setError("");
    try {
      const op = await api<Operation>(`/vms/${v.name}/${kind}`, "POST", body);
      setOps((prev) => [...prev, op]);
      setNotice(`${v.name}: ${kind} queued`);
      await load();
      return true;
    } catch (e) {
      setError((e as Error).message);
      return false;
    }
  };
  const saveRoute = (vm: VM, route: AppRoute) => action(vm, "share", route);
  const active = vms.find((v) => v.name === slug);
  const filtered = vms.filter(
    (v) =>
      v.name.includes(search.trim().toLowerCase()) &&
      (filter === "all" || v.state === filter),
  );
  const cap = host?.capacity;
  const runForm = async (
    e: FormEvent<HTMLFormElement>,
    fn: (data: FormData) => Promise<void>,
  ) => {
    e.preventDefault();
    setSubmitting(true);
    setError("");
    try {
      await fn(new FormData(e.currentTarget));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setSubmitting(false);
    }
  };
  if (!session)
    return (
      <main className="boot">
        <LogoMark />
        {!error && (
          <Loader2 className="spin" size={22} aria-label="Connecting" />
        )}
        {error && (
          <>
            <p role="alert">{error}</p>
            <Button
              onClick={() => {
                setError("");
                api<Session>("/session")
                  .then(setSession)
                  .catch((e) => setError(e.message));
              }}
            >
              Try again
            </Button>
          </>
        )}
      </main>
    );
  if (!session.authenticated)
    return (
      <main className="auth-shell">
        <div className="auth-art">
          <Link className="brand" href="/machines/">
            <LogoMark />
            one
            <span className="wordmark-dot">.</span>
          </Link>
          <div>
            <span className="eyebrow">YOUR METAL. YOUR RULES.</span>
            <h1>
              A little cloud.
              <br />
              All your own.
            </h1>
            <p>
              Persistent computers for the things
              <br />
              you want to put into the world.
            </p>
            <div className="auth-diagram">
              <Server size={40} />
              <span />
              <Box size={28} />
              <Box size={28} />
              <Box size={28} />
            </div>
          </div>
          <small>Open source. Self hosted. Yours.</small>
        </div>
        <section className="auth-form" data-steel="graphite">
          <div className="mobile-brand brand">
            <LogoMark />
            one.
          </div>
          <span className="eyebrow">WELCOME TO ONE</span>
          <h2>
            {session.needs_setup
              ? "Make yourself at home."
              : "Good to have you back."}
          </h2>
          <p>
            {session.needs_setup
              ? "Set up the administrator account for your personal cloud."
              : "Sign in to your personal cloud."}
          </p>
          <form
            onSubmit={(e) =>
              runForm(e, async (data) => {
                await api(
                  session.needs_setup ? "/setup" : "/login",
                  "POST",
                  session.needs_setup
                    ? {
                        token: data.get("token"),
                        password: data.get("password"),
                      }
                    : { password: data.get("password") },
                );
                const returnTo = new URLSearchParams(
                  window.location.search,
                ).get("return_to");
                if (returnTo) {
                  window.location.href =
                    "/api/v1/authorize?host=" + encodeURIComponent(returnTo);
                  return;
                }
                setSession(await api<Session>("/session"));
              })
            }
          >
            {session.needs_setup && (
              <label>
                Setup credential
                <input
                  name="token"
                  type="password"
                  required
                  autoComplete="off"
                  placeholder="Printed by one up or one serve"
                />
              </label>
            )}
            <label>
              {session.needs_setup ? "Create password" : "Password"}
              <input
                name="password"
                type="password"
                required
                minLength={session.needs_setup ? 12 : 1}
                maxLength={72}
                autoComplete={
                  session.needs_setup ? "new-password" : "current-password"
                }
                placeholder={
                  session.needs_setup
                    ? "At least 12 characters"
                    : "Enter your password"
                }
              />
            </label>
            {error && (
              <div className="alert error" role="alert">
                {error}
              </div>
            )}
            <Button kind="silver" className="wide" disabled={submitting}>
              {submitting ? <Loader2 size={16} className="spin" /> : null}
              {session.needs_setup ? "Set up One" : "Sign in"}
              <ArrowRight size={16} />
            </Button>
          </form>
          {session.demo && (
            <p className="demo-note">
              Demo environment · VM operations are simulated.
              <br />
              Use the setup credential printed in your terminal.
            </p>
          )}
          <small className="auth-foot">
            <ShieldCheck size={14} /> Your infrastructure stays under your
            control.
          </small>
        </section>
      </main>
    );
  if (tab === "device")
    return (
      <DeviceApproval
        key={params.get("code") || ""}
        code={params.get("code") || ""}
        done={() => router.push("/machines/")}
      />
    );
  return (
    <div className="app-shell">
      <a
        className="skip-link"
        href="#main-content"
        onClick={(e) => {
          e.preventDefault();
          document.getElementById("main-content")?.focus();
        }}
      >
        Skip to content
      </a>
      <div className="workspace-main">
        <header className="topbar" data-steel="graphite">
          <Link className="brand" href="/machines/" aria-label="One home">
            <LogoMark />
            <span>
              one<span className="brand-dot">.</span>
            </span>
          </Link>
          <span className="workspace-label">Personal cloud</span>
          <nav className="workspace-nav" aria-label="Cloud navigation">
            {(Object.keys(views) as Tab[]).map((id) => (
              <Link
                key={id}
                href={`/${id}/`}
                aria-current={
                  tab === id
                    ? "page"
                    : tab === "machine" && id === "machines"
                      ? "location"
                      : undefined
                }
              >
                {views[id].title}
              </Link>
            ))}
          </nav>
          <div className="workspace-tools">
            <button
              className="icon-button account-action"
              aria-label="Sign out"
              title="Sign out"
              onClick={async () => {
                try {
                  await api("/logout", "POST", {});
                  setSession(await api<Session>("/session"));
                } catch (e) {
                  setError((e as Error).message);
                }
              }}
            >
              <LogOut size={17} />
            </button>
          </div>
        </header>
        <main className="content" id="main-content" tabIndex={-1}>
          {host?.demo && (
            <div className="demo-banner">
              <Code2 size={15} /> You’re in demo mode. All controls work against
              simulated machines; no real VMs or DNS records are created.
            </div>
          )}
          {connectionError && (
            <div className="alert error" role="alert">
              <span>
                Unable to refresh your fleet.{" "}
                {vms.length > 0 && "Showing the last available data. "}
                {connectionError}
              </span>
              <button
                className="text-button"
                disabled={refreshing}
                onClick={() => void load()}
              >
                Try again
              </button>
            </div>
          )}
          {error && !creating && !resize && !deleting && (
            <div className="alert error" role="alert">
              {error}
              <button
                className="icon-button"
                aria-label="Dismiss error"
                onClick={() => setError("")}
              >
                <X size={15} />
              </button>
            </div>
          )}
          {notice && (
            <div className="toast" role="status">
              <Check size={16} />
              {notice}
            </div>
          )}
          {tab === "machine" ? (
            <>
              <Link className="back-to-machines" href="/machines/">
                <ArrowLeft size={14} />
                All machines
              </Link>
              <PageHeading
                context="MACHINE"
                qualifier={host?.provider_label}
                title={slug}
                description={active ? `Created ${date(active.created_at)}` : ""}
              >
                {active && (
                  <Badge
                    state={busy(ops, active.name) ? "updating" : active.state}
                  />
                )}
              </PageHeading>
            </>
          ) : (
            <PageHeading
              context={
                host?.demo
                  ? "DEMO WORKSPACE"
                  : host?.local_development
                    ? "LOCAL WORKSPACE"
                    : "PERSONAL CLOUD"
              }
              qualifier={host?.provider_label.toUpperCase()}
              title={views[tab].title}
              description={views[tab].description}
            >
              {tab === "machines" && (
                <Button kind="silver" onClick={() => setCreating(true)}>
                  <Plus size={15} /> Create machine
                </Button>
              )}
            </PageHeading>
          )}
          {tab === "machines" && (
            <div className="fleet-layout">
              <SteelPanel label="Host capacity" className="host-capacity">
                <div className="plate-heading">
                  <h2>
                    <Cpu size={15} />
                    Host capacity
                  </h2>
                  <span>Reserved capacity excluded</span>
                </div>
                <ResourceStrip
                  metrics={(
                    [
                      { key: "cpu", name: "CPU", icon: Cpu, unit: "vCPU" },
                      {
                        key: "memory_mib",
                        name: "Memory",
                        icon: MemoryStick,
                        unit: "",
                      },
                      {
                        key: "disk_gib",
                        name: "Storage",
                        icon: HardDrive,
                        unit: "GiB",
                      },
                    ] as const
                  ).map(({ key, name, icon, unit }) => {
                    const format = key === "memory_mib" ? size : String;
                    const total =
                      cap && Math.max(0, cap.total[key] - cap.reserved[key]);
                    const used = cap?.allocated[key];
                    return {
                      name,
                      icon,
                      unit,
                      value: used === undefined ? "—" : format(used),
                      max: total === undefined ? "—" : format(total),
                      percent:
                        total && used !== undefined ? (used * 100) / total : 0,
                    };
                  })}
                />
                <div className="capacity-foot">
                  <span className="meter-key" />
                  Allocated to machines
                </div>
              </SteelPanel>
              <SteelPanel label="Host connection" className="host-connection">
                <div className="plate-heading">
                  <h2>
                    <Server size={15} />
                    Host connection
                  </h2>
                  <span className="connection-state">
                    <i
                      data-state={
                        connectionError || host?.error
                          ? "error"
                          : host
                            ? "ready"
                            : "pending"
                      }
                    />
                    {connectionError
                      ? "Refresh failed"
                      : host?.error
                        ? "Attention"
                        : host
                          ? "Connected"
                          : "Connecting"}
                  </span>
                </div>
                <dl className="host-properties">
                  <div>
                    <dt>Domain</dt>
                    <dd>{host?.domain || "—"}</dd>
                  </div>
                  <div>
                    <dt>Host IP</dt>
                    <dd>{host?.public_ip || "—"}</dd>
                  </div>
                  <div>
                    <dt>Controller version</dt>
                    <dd>{host?.version || "—"}</dd>
                  </div>
                </dl>
              </SteelPanel>
              <SteelPanel label="Machine inventory" className="fleet-panel">
                <div className="fleet-heading">
                  <div>
                    <h2>Machine inventory</h2>
                    <small>
                      {vms.length} total ·{" "}
                      {vms.filter((v) => v.state === "running").length} running
                    </small>
                  </div>
                  <button
                    className="text-button"
                    disabled={refreshing}
                    aria-label="Refresh fleet"
                    onClick={() => void load()}
                  >
                    <RefreshCw size={14} className={refreshing ? "spin" : ""} />
                    {refreshing ? "Refreshing…" : "Refresh"}
                  </button>
                </div>
                <div className="fleet-toolbar">
                  <div className="search">
                    <Search size={16} />
                    <input
                      ref={searchInput}
                      onKeyDown={(e) => {
                        if (e.key === "Escape") {
                          setSearch("");
                          e.currentTarget.blur();
                        }
                      }}
                      aria-label="Search machines"
                      placeholder="Search machines…"
                      value={search}
                      onChange={(e) => setSearch(e.target.value)}
                    />
                    {search ? (
                      <button
                        className="icon-button"
                        aria-label="Clear search"
                        onClick={() => {
                          setSearch("");
                          searchInput.current?.focus();
                        }}
                      >
                        <X size={14} />
                      </button>
                    ) : (
                      <kbd>/</kbd>
                    )}
                  </div>
                  <select
                    aria-label="Filter by status"
                    value={filter}
                    onChange={(e) => setFilter(e.target.value)}
                  >
                    <option value="all">All statuses</option>
                    <option value="running">Running</option>
                    <option value="stopped">Stopped</option>
                    <option value="error">Error</option>
                  </select>
                </div>
                <div className="table-scroll">
                  <table>
                    <thead>
                      <tr>
                        <th>MACHINE</th>
                        <th>STATUS</th>
                        <th>RESOURCES</th>
                        <th>APP ACCESS</th>
                        <th>CREATED</th>
                        <th>
                          <span className="sr-only">Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {filtered.map((v) => (
                        <tr key={v.id}>
                          <td>
                            <a
                              className="machine-name"
                              href={machinePath(v.name)}
                            >
                              <span className="machine-icon">
                                <Box size={19} />
                              </span>
                              <span>
                                <strong>{v.name}</strong>
                                <small>{v.private_ip}</small>
                              </span>
                            </a>
                          </td>
                          <td>
                            {busy(ops, v.name) ? (
                              <Badge state="updating" />
                            ) : (
                              <Badge state={v.state} />
                            )}
                          </td>
                          <td>
                            <div className="resource-line">
                              {v.resources.cpu} vCPU <span>·</span>{" "}
                              {size(v.resources.memory_mib)}
                            </div>
                            <small>{v.resources.disk_gib} GiB disk</small>
                          </td>
                          <td>
                            <Link
                              className="access-button"
                              href={networkPath(v.name)}
                            >
                              {v.visibility === "public" ? (
                                <Globe2 size={13} />
                              ) : (
                                <LockKeyhole size={13} />
                              )}
                              <span>{v.visibility}</span>
                              <ChevronRight size={12} />
                            </Link>
                          </td>
                          <td className="muted small">{date(v.created_at)}</td>
                          <td>
                            <a
                              className="icon-button"
                              aria-label={"Manage " + v.name}
                              href={machinePath(v.name)}
                            >
                              <ChevronRight size={16} />
                            </a>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {loading ? (
                  <div className="empty">
                    <Loader2 className="spin" />
                    Connecting to your fleet…
                  </div>
                ) : filtered.length === 0 ? (
                  <div className="empty">
                    <div className="empty-icon">
                      <Box size={28} />
                    </div>
                    <h3>
                      {connectionError && !host
                        ? "Fleet unavailable"
                        : vms.length
                          ? "No matching machines"
                          : "No machines yet"}
                    </h3>
                    <p>
                      {connectionError && !host
                        ? "Check your connection and try refreshing again."
                        : vms.length
                          ? "Try another name or status."
                          : host?.local_development
                            ? "Create a Firecracker VM with a persistent disk and a local app URL."
                            : "Create your first machine. Your network, disk, and HTTPS are taken care of."}
                    </p>
                    {vms.length > 0 && (
                      <Button
                        kind="dark"
                        onClick={() => {
                          setSearch("");
                          setFilter("all");
                        }}
                      >
                        Clear filters
                      </Button>
                    )}
                    {!vms.length && !connectionError && (
                      <Button kind="silver" onClick={() => setCreating(true)}>
                        <Plus size={16} />
                        Create your first machine
                      </Button>
                    )}
                  </div>
                ) : null}
                <footer className="table-footer">
                  <span>
                    {filtered.length} of {vms.length} shown
                  </span>
                  <span className="fleet-command">
                    <Terminal size={13} />
                    <code>one list</code>
                    <Copy value="one list" label="Copy list command" />
                  </span>
                </footer>
              </SteelPanel>
            </div>
          )}
          {tab === "machine" && !active && !connectionError && (
            <SteelPanel className="detail-panel">
              {loading ? (
                <p role="status">Loading machine…</p>
              ) : (
                <div className="empty">
                  <Box size={24} />
                  <h2>Machine not found</h2>
                  <p>There is no machine named {slug} on this host.</p>
                  <Link href="/machines/">View machines</Link>
                </div>
              )}
            </SteelPanel>
          )}
          {tab === "machine" && active && (
            <div className="machine-page">
              <SteelPanel
                className="detail-panel"
                label="Machine configuration"
              >
                <div className="section-heading">
                  <h2>
                    <Cpu size={16} />
                    Configuration
                  </h2>
                </div>
                <dl className="machine-facts">
                  <div>
                    <dt>CPU</dt>
                    <dd>{active.resources.cpu} vCPU</dd>
                  </div>
                  <div>
                    <dt>Memory</dt>
                    <dd>{size(active.resources.memory_mib)}</dd>
                  </div>
                  <div>
                    <dt>Storage</dt>
                    <dd>{active.resources.disk_gib} GiB</dd>
                  </div>
                  <div>
                    <dt>Private IP</dt>
                    <dd>{active.private_ip || "Pending"}</dd>
                  </div>
                </dl>
                {active.error && (
                  <div className="alert error">{active.error}</div>
                )}
                <div className="detail-actions">
                  <Button
                    disabled={busy(ops, active.name)}
                    kind="dark"
                    onClick={() =>
                      action(
                        active,
                        active.state === "running" ? "stop" : "start",
                      )
                    }
                  >
                    {active.state === "running"
                      ? "Stop machine"
                      : "Start machine"}
                  </Button>
                  <Button
                    disabled={
                      busy(ops, active.name) || active.state !== "running"
                    }
                    kind="dark"
                    onClick={() => action(active, "restart")}
                  >
                    Restart
                  </Button>
                  <Button
                    kind="dark"
                    disabled={
                      busy(ops, active.name) ||
                      !host?.resize_mode ||
                      !(
                        active.state === "stopped" ||
                        (host.resize_mode === "online" &&
                          active.state === "running")
                      )
                    }
                    title={
                      !host?.resize_mode
                        ? "This runtime does not support resizing"
                        : host.resize_mode === "stopped" &&
                            active.state === "running"
                          ? "Stop the machine before resizing"
                          : undefined
                    }
                    onClick={() => setResize(active)}
                  >
                    Resize
                  </Button>
                  <button
                    className="danger-button"
                    disabled={busy(ops, active.name)}
                    onClick={() => setDeleting(active)}
                  >
                    <Trash2 size={14} />
                    Delete
                  </button>
                </div>
              </SteelPanel>
              <SteelPanel className="detail-panel" label="Machine access">
                <div className="section-heading">
                  <h2>
                    <Terminal size={16} />
                    Access
                  </h2>
                  <Link
                    className="access-button"
                    href={networkPath(active.name)}
                  >
                    {active.visibility} app access <ChevronRight size={12} />
                  </Link>
                </div>
                <div className="detail-columns">
                  <div>
                    <span className="field-label">CONNECT OVER SSH</span>
                    <div className="code-copy">
                      <code>{`one ssh ${active.name}`}</code>
                      <Copy value={`one ssh ${active.name}`} />
                    </div>
                    <small className="muted">
                      {session.demo
                        ? "Guest SSH is available on an installed host."
                        : !keys.length
                          ? "Connect your CLI once to enable SSH access."
                          : active.access_status === "error"
                            ? active.access_error
                            : active.access_status === "pending"
                              ? active.state === "stopped"
                                ? "Access changes apply on next start."
                                : "Updating approved devices…"
                              : "Access is managed through your approved devices."}
                    </small>
                  </div>
                  <div>
                    <span className="field-label">APP URL</span>
                    <div className="code-copy">
                      <AppLink vm={active} />
                      {active.state === "running" &&
                        active.visibility !== "disabled" && (
                          <Copy value={active.url} label="Copy app URL" />
                        )}
                    </div>
                    <AppRouteForm
                      key={active.id}
                      className="machine-route"
                      vm={active}
                      disabled={busy(ops, active.name)}
                      onSave={saveRoute}
                    />
                  </div>
                </div>
              </SteelPanel>
            </div>
          )}
          {tab === "network" && (
            <>
              <div className="network-summary" data-steel="graphite">
                <div className="network-symbol">
                  <Globe2 size={28} />
                </div>
                <div>
                  <h2>App routing</h2>
                  <p>
                    <code>*.{host?.domain || "your-domain"}</code>{" "}
                    {host?.local_development
                      ? "opens guest apps through this computer’s development server."
                      : "routes to your host. DNS and TLS are managed automatically."}
                  </p>
                </div>
                <span className="pill">
                  <ShieldCheck size={14} />
                  {host?.local_development
                    ? "Local HTTP"
                    : host?.demo
                      ? "Simulated"
                      : "Automatic TLS"}
                </span>
              </div>
              <div className="network-grid">
                <SteelPanel className="info-card">
                  <span className="field-label">
                    <ArrowDownLeft size={15} />
                    INGRESS
                  </span>
                  <h3>Private unless you say otherwise.</h3>
                  <p>
                    Each machine has its own{" "}
                    {host?.local_development ? "local HTTP" : "HTTPS"} URL. Make
                    an app public when it’s ready, or keep it behind your login.
                  </p>
                </SteelPanel>
                <SteelPanel className="info-card">
                  <span className="field-label">
                    <ArrowUpRight size={15} />
                    EGRESS
                  </span>
                  <h3>Internet, included.</h3>
                  <p>
                    Your VM provider configures guest DNS and outbound
                    connectivity.
                  </p>
                </SteelPanel>
              </div>
              <SteelPanel className="fleet-panel">
                <div className="fleet-heading">
                  <h2>App routes</h2>
                  <span className="muted small">Bind your app to 0.0.0.0</span>
                </div>
                {!vms.length && (
                  <div className="empty">
                    <Network size={28} />
                    <h3>No app routes yet</h3>
                    <p>
                      Create a machine to get{" "}
                      {host?.local_development
                        ? "a local app URL"
                        : "a managed HTTPS URL"}
                      .
                    </p>
                  </div>
                )}
                {vms.map((v) => (
                  <AppRouteForm
                    className={
                      "route-row " + (selected === v.name ? "highlight" : "")
                    }
                    key={v.id}
                    vm={v}
                    disabled={busy(ops, v.name)}
                    onSave={saveRoute}
                  >
                    <div className="route-machine">
                      <div className="machine-icon">
                        <Box size={18} />
                      </div>
                      <div>
                        <a href={machinePath(v.name)}>
                          <strong>{v.name}</strong>
                        </a>
                        <AppLink vm={v} />
                      </div>
                    </div>
                  </AppRouteForm>
                ))}
              </SteelPanel>
            </>
          )}
          {tab === "activity" && (
            <SteelPanel className="fleet-panel">
              <div className="fleet-heading">
                <h2>Operation history</h2>
                <span className="muted small">Persisted across restarts</span>
              </div>
              {!ops.length && (
                <div className="empty">
                  <Layers3 size={28} />
                  <h3>A fresh start</h3>
                  <p>Your fleet’s changes will appear here.</p>
                </div>
              )}
              {[...ops].reverse().map((o) => (
                <div className="activity-row" key={o.id}>
                  <span className={"activity-icon " + o.status}>
                    {o.status === "succeeded" ? (
                      <Check size={17} />
                    ) : o.status === "failed" ? (
                      <X size={17} />
                    ) : (
                      <Loader2 size={17} className="spin" />
                    )}
                  </span>
                  <div>
                    <strong>
                      {o.action[0].toUpperCase() + o.action.slice(1)}{" "}
                      <span className="mono">{o.vm}</span>
                    </strong>
                    <small>{o.error || o.id}</small>
                  </div>
                  <Badge state={o.status} />
                  <time>{date(o.created_at)}</time>
                </div>
              ))}
            </SteelPanel>
          )}
          {tab === "settings" && (
            <div className="settings-grid">
              <SteelPanel className="fleet-heading appearance-setting">
                <h2>
                  <Palette size={17} />
                  Appearance
                </h2>
                <AppearanceControl />
              </SteelPanel>
              <SteelPanel className="fleet-panel">
                <div className="fleet-heading">
                  <h2>
                    <KeyRound size={17} />
                    SSH access
                  </h2>
                </div>
                <p className="section-description">
                  Approve your computer once to access every machine. New
                  machines automatically use your approved keys. Revoking a key
                  removes it from running machines; stopped machines update on
                  next start. Existing SSH sessions stay open.
                </p>
                <div className="settings-form cli-onboarding">
                  <strong>Connect this computer</strong>
                  <p className="muted small">
                    Run this in your terminal, then approve the matching code in
                    your browser. No API token is needed.
                  </p>
                  <div className="code-copy">
                    <code>{`one login --endpoint ${typeof window !== "undefined" ? window.location.origin : "https://one.example.com"}`}</code>
                    <Copy
                      value={`one login --endpoint ${typeof window !== "undefined" ? window.location.origin : "https://one.example.com"}`}
                      label="Copy CLI login command"
                    />
                  </div>
                  <p className="muted small">
                    Sign in with your owner password if asked. One registers
                    your public key after approval and creates a local key if
                    needed. Your private key stays on your computer.
                  </p>
                </div>
                {!keys.length && (
                  <p className="section-description">
                    No devices approved yet. You can create machines now and
                    connect your CLI when you’re ready.
                  </p>
                )}
                {keys.map((k) => (
                  <div className="credential-row" key={k.id}>
                    <KeyRound size={16} />
                    <div>
                      <strong>{k.name}</strong>
                      <code>
                        {k.fingerprint || `${k.public_key.slice(0, 42)}…`}
                      </code>
                    </div>
                    <button
                      className="icon-button danger"
                      aria-label={"Remove key " + k.name}
                      onClick={async () => {
                        try {
                          await api("/keys/" + k.id, "DELETE");
                          await load();
                          setNotice("Key revoked. Updating fleet access.");
                        } catch (e) {
                          setError((e as Error).message);
                        }
                      }}
                    >
                      <Trash2 size={15} />
                    </button>
                  </div>
                ))}
                {vms.length > 0 && (
                  <div className="access-status-list">
                    <strong className="field-label">FLEET ACCESS</strong>
                    {vms.map((vm) => (
                      <div
                        className="access-status-row"
                        key={vm.id}
                        aria-label={`SSH access for ${vm.name}`}
                      >
                        <span className="mono">{vm.name}</span>
                        <span className="muted small">
                          {vm.access_status === "error"
                            ? vm.access_error || "Access needs attention"
                            : vm.access_status === "pending"
                              ? vm.state === "stopped"
                                ? "Updates on next start"
                                : "Syncing…"
                              : vm.access_status === "not_configured"
                                ? "No approved devices"
                                : "Up to date"}
                        </span>
                      </div>
                    ))}
                  </div>
                )}
                <details className="manual-key">
                  <summary>Add a public key manually</summary>
                  <form
                    className="settings-form"
                    onSubmit={(e) => {
                      const form = e.currentTarget;
                      runForm(e, async (data) => {
                        await api("/keys", "POST", {
                          name: data.get("name"),
                          public_key: data.get("key"),
                        });
                        form.reset();
                        await load();
                        setNotice("SSH key approved. Updating fleet access.");
                      });
                    }}
                  >
                    <label>
                      Key name
                      <input
                        name="name"
                        required
                        maxLength={100}
                        placeholder="My laptop"
                      />
                    </label>
                    <label>
                      Public key
                      <textarea
                        name="key"
                        required
                        placeholder="ssh-ed25519 AAAA…"
                        rows={3}
                      />
                    </label>
                    <Button kind="dark" disabled={submitting}>
                      <Plus size={15} />
                      Add SSH key
                    </Button>
                  </form>
                </details>
              </SteelPanel>
              <SteelPanel className="fleet-panel">
                <div className="fleet-heading">
                  <h2>
                    <Terminal size={17} />
                    API tokens
                  </h2>
                </div>
                <p className="section-description">
                  Advanced automation credentials. CLI login uses browser
                  approval. Tokens grant full fleet access. A new token is shown
                  once. Revoking a token immediately blocks its future requests.
                </p>
                {newToken && (
                  <div className="token-reveal">
                    <strong>Copy your token now</strong>
                    <div className="code-copy">
                      <code>{newToken}</code>
                      <Copy value={newToken} />
                    </div>
                    <button
                      className="text-button"
                      onClick={() => setNewToken("")}
                    >
                      I’ve saved it
                    </button>
                  </div>
                )}
                {tokens.map((t) => (
                  <div className="credential-row" key={t.id}>
                    <Terminal size={16} />
                    <div>
                      <strong>{t.name}</strong>
                      <small>Expires {date(t.expires)}</small>
                    </div>
                    <button
                      className="icon-button danger"
                      aria-label={"Revoke token " + t.name}
                      onClick={async () => {
                        try {
                          await api("/tokens/" + t.id, "DELETE");
                          await load();
                        } catch (e) {
                          setError((e as Error).message);
                        }
                      }}
                    >
                      <Trash2 size={15} />
                    </button>
                  </div>
                ))}
                <form
                  className="settings-form"
                  onSubmit={(e) => {
                    const form = e.currentTarget;
                    runForm(e, async (data) => {
                      const t = await api<{ token: string }>(
                        "/tokens",
                        "POST",
                        { name: data.get("name") },
                      );
                      setNewToken(t.token);
                      form.reset();
                      await load();
                    });
                  }}
                >
                  <label>
                    Token name
                    <input
                      name="name"
                      required
                      maxLength={100}
                      placeholder="Local CLI"
                    />
                  </label>
                  <Button kind="dark" disabled={submitting}>
                    <Plus size={15} />
                    Create token
                  </Button>
                </form>
              </SteelPanel>
              <SteelPanel className="info-card installation">
                <span className="field-label">
                  <Server size={15} />
                  INSTALLATION
                </span>
                <div>
                  <span>Domain</span>
                  <code>{host?.domain}</code>
                </div>
                <div>
                  <span>Public IPv4</span>
                  <code>{host?.public_ip}</code>
                </div>
                <div>
                  <span>Runtime</span>
                  <code>{host?.provider_label || "—"}</code>
                </div>
                <div>
                  <span>License</span>
                  <code>Apache-2.0</code>
                </div>
                {host?.error && <div className="alert error">{host.error}</div>}
              </SteelPanel>
            </div>
          )}
          <footer className="content-footer">
            <Link href="/design/">
              Design system <ArrowUpRight size={12} />
            </Link>
            {host?.provider_docs && (
              <a href={host.provider_docs} target="_blank" rel="noreferrer">
                {host.provider_label} documentation <ArrowUpRight size={12} />
              </a>
            )}
          </footer>
        </main>
      </div>
      {creating && (
        <Modal
          pending={submitting}
          title="A new machine."
          subtitle="A persistent computer, ready for whatever comes next."
          close={() => setCreating(false)}
        >
          <form
            onSubmit={(e) =>
              runForm(e, async (data) => {
                const op = await api<Operation>("/vms", "POST", {
                  name: data.get("name"),
                  resources: {
                    cpu: Number(data.get("cpu")),
                    memory_mib: Number(data.get("memory")),
                    disk_gib: Number(data.get("disk")),
                  },
                });
                setOps((prev) => [...prev, op]);
                setCreating(false);
                setNotice("Machine creation queued");
                await load();
              })
            }
          >
            <label>
              Machine name
              <input
                name="name"
                required
                pattern="[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?"
                maxLength={63}
                placeholder="my-next-idea"
              />
              <small>
                Your URL: &lt;name&gt;.{host?.domain}
                {host?.local_development && window.location.port
                  ? `:${window.location.port}`
                  : ""}
              </small>
            </label>
            <div className="resource-fields">
              <label>
                vCPU
                <input
                  name="cpu"
                  type="number"
                  min={1}
                  required
                  defaultValue={1}
                />
              </label>
              <label>
                Memory · MiB
                <input
                  name="memory"
                  type="number"
                  min={512}
                  step={256}
                  required
                  defaultValue={1024}
                />
              </label>
              <label>
                Disk · GiB
                <input
                  name="disk"
                  type="number"
                  min={10}
                  required
                  defaultValue={10}
                />
              </label>
            </div>
            <div className="create-summary">
              <ShieldCheck size={17} />
              <div>
                <strong>Everything else is handled.</strong>
                <p>
                  {host?.provider === "firecracker" || host?.provider === "qemu"
                    ? "Ubuntu Linux"
                    : "Debian Linux"}{" "}
                  · Persistent disk ·{" "}
                  {host?.local_development
                    ? "Private local app"
                    : "Private HTTPS"}{" "}
                  · Outbound internet
                </p>
                <p>
                  {keys.length
                    ? "Your approved devices get SSH access automatically."
                    : "Create now, then connect your CLI once in Settings to enable SSH access."}
                </p>
              </div>
            </div>
            {error && (
              <div className="alert error" role="alert">
                {error}
              </div>
            )}
            <div className="modal-actions">
              <Button
                kind="dark"
                type="button"
                disabled={submitting}
                onClick={() => setCreating(false)}
              >
                Cancel
              </Button>
              <Button kind="silver" disabled={submitting}>
                {submitting ? (
                  <Loader2 size={16} className="spin" />
                ) : (
                  <Plus size={16} />
                )}
                Create machine
              </Button>
            </div>
          </form>
        </Modal>
      )}
      {resize && (
        <Modal
          pending={submitting}
          title={"Resize " + resize.name}
          subtitle="CPU and memory can change. Disks can only grow."
          close={() => setResize(null)}
        >
          <form
            onSubmit={(e) =>
              runForm(e, async () => {
                if (
                  await action(resize, "resize", {
                    resources: resize.resources,
                  })
                )
                  setResize(null);
              })
            }
          >
            <ResourceFields
              minimumDisk={
                vms.find((vm) => vm.name === resize.name)?.resources.disk_gib
              }
              value={resize.resources}
              onChange={(r) => setResize({ ...resize, resources: r })}
            />
            {host?.resize_mode === "stopped" && (
              <p className="muted small">
                Disk and filesystem expansion completes on the next boot.
              </p>
            )}
            {error && (
              <div className="alert error" role="alert">
                {error}
              </div>
            )}
            <div className="modal-actions">
              <Button
                kind="dark"
                type="button"
                disabled={submitting}
                onClick={() => setResize(null)}
              >
                Cancel
              </Button>
              <Button kind="silver" disabled={submitting}>
                Save resources
              </Button>
            </div>
          </form>
        </Modal>
      )}
      {deleting && (
        <Modal
          pending={submitting}
          title={"Delete " + deleting.name + "?"}
          subtitle="This permanently removes the machine and its disk. This cannot be undone."
          close={() => setDeleting(null)}
        >
          {error && (
            <div className="alert error" role="alert">
              {error}
            </div>
          )}
          <div className="delete-summary">
            <HardDrive size={22} />
            {deleting.resources.disk_gib} GiB of persistent storage will be
            removed.
          </div>
          <div className="modal-actions">
            <Button
              kind="dark"
              disabled={submitting}
              onClick={() => setDeleting(null)}
            >
              Keep machine
            </Button>
            <Button
              kind="danger"
              disabled={submitting}
              onClick={async () => {
                setSubmitting(true);
                if (await action(deleting, "delete")) {
                  setDeleting(null);
                  router.replace("/machines/", { scroll: false });
                }
                setSubmitting(false);
              }}
            >
              <Trash2 size={15} />
              Delete machine
            </Button>
          </div>
        </Modal>
      )}
    </div>
  );
}
