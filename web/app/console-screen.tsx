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
import { MaterialControls, MaterialPlate, StatusBadge } from "../design-system/material";
import material from "../design-system/material.module.css";
import { OwnerAuth, type OwnerSession as Session } from "./owner-auth";
import { api } from "./api";
import { Modal } from "./console-modal";
import { SharedCredentialsPanel } from "./shared-credentials-panel";
import { EgressPanel } from "./egress-panel";
import Link from "next/link";
import { usePathname, useRouter, useSearchParams } from "next/navigation";
import {
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Box,
  Check,
  ChevronRight,
  BookOpen,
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
  useAppearance,
  Button,
  Copy,
  LogoMark,
} from "../design-system/components";

import {
  PageHeading,
  ResourceStrip,
  SectionHead,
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
  ssh_destination?: string;
  ssh_ready?: boolean;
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
type Token = { key_id?: string; id: string; name: string; expires: string };
type Gateway = {
  mode: "direct" | "migration" | "tunnel";
  available: boolean;
  authority: string;
  sessions: { id: string; machine: string; device: string; credential: string; started: string }[];
  events: { machine: string; device: string; event: string; time: string }[];
  last: Record<string, string>;
};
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
  credential_egress?: boolean;
  error: string;
  capacity: {
    total: Resources;
    reserved: Resources;
    allocated: Resources;
    free_disk_gib: number;
  };
};

type Tab = "machines" | "network" | "activity" | "settings";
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
      <div className="route-controls">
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
      </div>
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

function DeviceApproval({ done, hostnameSSH }: { done: () => void; hostnameSSH: boolean }) {
  type Device = { name: string; fingerprint: string; status: string; expires: string; created: string; request_ip: string };
  const [device, setDevice] = useState<Device | null>(null);
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const [working, setWorking] = useState(false);
  const [expired, setExpired] = useState(false);
  const [now, setNow] = useState(Date.now);
  const review = async (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    setWorking(true);
    setError("");
    const normalized = code.trim().toUpperCase().replace(/^([A-F0-9]{4})-?([A-F0-9]{4})$/, "$1-$2");
    try {
      const result = await api<Device>("/device/request", "POST", { user_code: normalized });
      setNow(Date.now());
      setCode(normalized);
      setDevice(result);
    } catch (err) {
      setError((err as Error).message);
    } finally {
      setWorking(false);
    }
  };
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
    const tick = setInterval(() => setNow(Date.now()), 15000);
    return () => { clearTimeout(timeout); clearInterval(tick); };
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
        {!device && (
          <form onSubmit={review}>
            <label htmlFor="approval-code">Code from your terminal</label>
            <input id="approval-code" className="device-code" autoComplete="off" spellCheck={false}
              placeholder="ABCD-1234" pattern="[A-Fa-f0-9]{4}-?[A-Fa-f0-9]{4}" maxLength={9}
              value={code} onChange={e => setCode(e.target.value)} required />
            <p className="muted small">Use the code printed by the <code>one login</code> command you started.</p>
            <div className="modal-actions"><Button disabled={working}>Review request</Button></div>
          </form>
        )}
        {device && !decided && (
          <>
            <p>Device name supplied by the requester · <strong><bdi>{device.name}</bdi></strong></p>
            <p>Source IP <code>{device.request_ip || "unavailable"}</code> · Requested <time dateTime={device.created} title={new Date(device.created).toLocaleString()}>{Math.max(0, Math.floor((now - Date.parse(device.created)) / 60000))} min ago</time></p>
            {device.fingerprint && (
              <>
                <span className="field-label">SSH KEY FINGERPRINT</span>
                <code className="device-fingerprint">{device.fingerprint}</code>
              </>
            )}
            <p className="muted small">
              Approving grants this computer control of your fleet
              {device.fingerprint ? " and SSH access with sudo on every machine" : ""}.
            </p>
            <div className="modal-actions">
              <Button
                kind="dark"
                disabled={working || expired}
                onClick={() => decide(false)}
              >
                Deny
              </Button>
              <Button
                disabled={working || expired}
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
              ? hostnameSSH && device.fingerprint
                ? "Return to your terminal to choose whether One can update ~/.ssh/config for hostname SSH. You can also run one ssh-config install later."
                : "Return to your terminal. Your CLI will finish signing in automatically."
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
  const [gateway, setGateway] = useState<Gateway | null>(null);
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
          api<Gateway>("/ssh/sessions"),
        ]);
        setVMs(results[0]);
        setHost(results[1]);
        setOps(results[2]);
        setKeys(results[3]);
        setTokens(results[4]);
        setGateway(results[5]);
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
    gateway,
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

export function ConsoleScreen({ tab, claimPage = false }: { tab: Tab | "machine" | "device"; claimPage?: boolean }) {
  const appearance = useAppearance();
  const leadMaterial = appearance.settings.finish === "mixed" ? "silver" : "graphite";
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
    gateway,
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
      const op = await api<Operation>(`/vms/${v.name}/${kind}`, "POST", body, { "If-Match": v.id });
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
  if (!session.authenticated || claimPage)
    return (
      <main className="auth-shell">
        <SteelPanel className="auth-form">
          <header className="auth-header">
            <Link className="brand" href="/machines/" aria-label="One home">
              <LogoMark />
              one<span className="wordmark-dot">.</span>
            </Link>
            <code>{window.location.host}</code>
          </header>
          <OwnerAuth session={session} claimPage={claimPage} onDone={async () => {
            const returnTo = new URLSearchParams(window.location.search).get("return_to");
            if (returnTo) { window.location.assign("/api/v1/authorize?host=" + encodeURIComponent(returnTo)); return; }
            setSession(await api<Session>("/session"));
            if (claimPage) router.replace("/machines/");
          }} />
          <Link className="auth-foot" href="/docs/">
            <BookOpen size={14} /> Setup and sign-in guides
          </Link>
        </SteelPanel>
      </main>
    );
  if (tab === "device")
    return (
      <DeviceApproval
        hostnameSSH={!!gateway?.authority}
        done={() => router.push("/machines/")}
      />
    );
  const endpoint = window.location.hostname === "one.localhost"
    ? `http://127.0.0.1:${window.location.port}`
    : window.location.origin;
  const loginCommand = `one login --endpoint ${endpoint}`;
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
        <header className="topbar" data-steel={appearance.settings.finish === "mixed" ? undefined : "graphite"}>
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
              qualifier={tab === "settings" ? undefined : host?.provider_label.toUpperCase()}
              title={views[tab].title}
              description={views[tab].description}
            >
              {tab === "settings" && host && (
                <StatusBadge
                  title={connectionError || host.error ? "Host needs attention" : "Host connected"}
                  error={!!(connectionError || host.error)}
                  version={host.version}
                >
                  {vms.length} {vms.length === 1 ? "machine" : "machines"} ·{" "}
                  {vms.filter((vm) => vm.state === "running").length} running
                </StatusBadge>
              )}
              {tab === "machines" && (
                <Button kind="silver" onClick={() => setCreating(true)}>
                  <Plus size={15} /> Create machine
                </Button>
              )}
            </PageHeading>
          )}
          {tab === "machines" && (
            <div className="fleet-layout">
              <SteelPanel surface={leadMaterial} label="Host capacity" className="host-capacity">
                <div className="plate-heading">
                  <h2>
                    <Cpu size={15} />
                    Host capacity
                  </h2>
                  <span title="Excludes the resources reserved for the host">Allocated / usable</span>
                </div>
                <ResourceStrip
                  metrics={(
                    [
                      { key: "cpu", name: "CPU", icon: Cpu, unit: "vCPU" },
                      {
                        key: "memory_mib",
                        name: "Memory",
                        icon: MemoryStick,
                        unit: "MiB",
                      },
                      {
                        key: "disk_gib",
                        name: "Storage",
                        icon: HardDrive,
                        unit: "GiB",
                      },
                    ] as const
                  ).map(({ key, name, icon, unit }) => {
                    const total =
                      cap && Math.max(0, cap.total[key] - cap.reserved[key]);
                    const used = cap?.allocated[key];
                    const inGiB = key === "memory_mib" && total !== undefined && total >= 1024;
                    const format = (value?: number) => {
                      if (value === undefined) return "—";
                      return inGiB ? String(Number((value / 1024).toFixed(1))) : String(value);
                    };
                    return {
                      name,
                      icon,
                      unit: inGiB ? "GiB" : unit,
                      value: format(used),
                      max: format(total),
                      percent:
                        total && used !== undefined ? (used * 100) / total : 0,
                    };
                  })}
                />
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
                    <dt>Controller</dt>
                    <dd>{host?.version || "—"}</dd>
                  </div>
                </dl>
              </SteelPanel>
              <SteelPanel label="Machine inventory" className="fleet-panel">
                <div className="fleet-toolbar">
                  <div className="inventory-title">
                    <h2><Box size={16} />Machine inventory</h2>
                    <span>
                      {vms.length} total ·{" "}
                      {vms.filter((v) => v.state === "running").length} running
                    </span>
                  </div>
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
                  <button
                    className="icon-button"
                    disabled={refreshing}
                    aria-label="Refresh fleet"
                    title={refreshing ? "Refreshing…" : "Refresh fleet"}
                    onClick={() => void load()}
                  >
                    <RefreshCw size={15} className={refreshing ? "spin" : ""} />
                  </button>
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
                    <Box size={20} />
                    <div>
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
                              : host?.demo
                                ? "Try creating a machine and opening its simulated app."
                                : "Create your first machine with a private app URL."}
                        {!vms.length && !connectionError && host && (
                          <>
                            {" "}
                            <Link
                              className="guide-link"
                              href={host.demo ? "/docs/demo/create/" : "/docs/machines/"}
                            >
                              First machine guide
                            </Link>
                          </>
                        )}
                      </p>
                    </div>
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
                  <Box size={20} />
                  <div><h2>Machine not found</h2><p>There is no machine named {slug} on this host.</p></div>
                  <Link href="/machines/">View machines</Link>
                </div>
              )}
            </SteelPanel>
          )}
          {tab === "machine" && active && (
            <div className="machine-page">
              <SteelPanel
                className="detail-panel"
                surface={leadMaterial}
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
                    <span className="field-label">
                      CONNECT OVER SSH
                      {active.ssh_destination && <span className="ssh-state" data-ready={active.ssh_ready}>{active.ssh_ready ? "Ready" : active.state === "stopped" ? "Stopped" : "Unavailable"}</span>}
                    </span>
                    <div className="code-copy">
                      <code>{active.ssh_destination ? active.ssh_command : `one ssh ${active.name}`}</code>
                      <Copy value={active.ssh_destination ? active.ssh_command : `one ssh ${active.name}`} />
                    </div>
                  </div>
                  <small className="muted">
                    {active.ssh_destination && active.ssh_ready ? (
                      <span>Enable hostname SSH with <code>one ssh-config install</code><br />Or use <code>one ssh {active.name}</code></span>
                    ) : session.demo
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
                <AppRouteForm
                  key={active.id}
                  className="machine-route"
                  vm={active}
                  disabled={busy(ops, active.name)}
                  onSave={saveRoute}
                >
                  <div>
                    <span className="field-label">APP URL</span>
                    <div className="code-copy">
                      <AppLink vm={active} />
                      {active.state === "running" &&
                        active.visibility !== "disabled" && (
                          <Copy value={active.url} label="Copy app URL" />
                        )}
                    </div>
                  </div>
                </AppRouteForm>
              </SteelPanel>
              {host?.credential_egress && (
                <EgressPanel key={active.id} name={active.name} id={active.id} running={active.state === "running"} />
              )}
            </div>
          )}
          {tab === "network" && (
            <>
              <SteelPanel surface={leadMaterial} className="routing-summary" label="App routing">
                <div className="fleet-heading">
                  <h2><Globe2 size={16} />App routing</h2>
                  <span className="pill"><ShieldCheck size={14} />
                    {host?.local_development ? "Local HTTP" : host?.demo ? "Simulated" : "Automatic TLS"}
                  </span>
                </div>
                <dl className="routing-facts">
                  <div>
                    <dt><ArrowDownLeft size={14} />Ingress</dt>
                    <dd><code>*.{host?.domain || "your-domain"}</code> routes to your {host?.local_development ? "development server" : "host"}. Each app starts private.</dd>
                  </div>
                  <div>
                    <dt><ArrowUpRight size={14} />Egress</dt>
                    <dd>Your VM provider manages guest DNS and outbound internet access.</dd>
                  </div>
                </dl>
              </SteelPanel>
              <SteelPanel surface={leadMaterial} className="fleet-panel" label="App routes">
                <div className="fleet-heading">
                  <h2><Network size={16} />App routes</h2>
                  <span className="muted small">Bind your app to 0.0.0.0</span>
                </div>
                {!vms.length && (
                  <div className="empty">
                    <Network size={20} />
                    <div><h3>No app routes yet</h3>
                    <p>
                      Create a machine to get{" "}
                      {host?.local_development
                        ? "a local app URL"
                        : "a managed HTTPS URL"}
                      .
                    </p></div>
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
              {gateway && (
                <SteelPanel surface={leadMaterial} className="fleet-panel ssh-gateway" label="SSH gateway">
                  <div className="fleet-heading">
                    <h2><Terminal size={16} />SSH gateway</h2>
                    <span className="muted small">
                      {gateway.mode === "direct" ? "Direct SSH" : <>
                        {gateway.mode === "migration" ? "Migration" : "Tunnel"} · {gateway.available ? "Online" : "Offline"} · {gateway.sessions.length} active
                      </>}
                    </span>
                  </div>
                  {gateway.sessions.map((connection) => (
                    <div className="credential-row" key={connection.id}>
                      <Terminal size={16} />
                      <div>
                        <strong>{connection.machine}</strong>
                        <small>{tokens.find(t => t.id === connection.credential)?.name || "Approved device"} · {Math.max(0, Math.floor((Date.now() - Date.parse(connection.started)) / 60000))} min</small>
                      </div>
                      <button className="access-button" onClick={async () => {
                        try {
                          await api("/ssh/sessions/" + connection.id, "DELETE");
                          await load();
                        } catch (e) { setError((e as Error).message); }
                      }}>Disconnect</button>
                    </div>
                  ))}
                </SteelPanel>
              )}
            </>
          )}
          {tab === "activity" && !!gateway?.events.length && (
            <SteelPanel className="fleet-panel routing-summary" label="SSH activity">
              <header className="fleet-heading">
                <h2><Terminal size={16} />SSH activity</h2>
                <span className="muted small">Recent connections</span>
              </header>
              <div className="ssh-history">
                {[...gateway.events].reverse().map((event, i) => (
                  <div className="credential-row" key={event.time + i}>
                    <Terminal size={16} />
                    <div>
                      <strong>{event.machine || "SSH"} · {event.event}</strong>
                      <small>{tokens.find(t => t.id === event.device)?.name || (event.device ? "Former device" : "Unknown device")} · {date(event.time)}</small>
                    </div>
                  </div>
                ))}
              </div>
            </SteelPanel>
          )}
          {tab === "activity" && (
            <SteelPanel className="fleet-panel">
              <header className="fleet-heading" data-steel={leadMaterial === "silver" ? "silver" : undefined}>
                <h2><Layers3 size={16} />Operation history</h2>
                <span className="muted small">Persisted across restarts</span>
              </header>
              {!ops.length && (
                <div className="empty">
                  <Layers3 size={20} />
                  <div><h3>No operations yet</h3><p>Machine operations will appear here.</p></div>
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
              <section className={material.foundation} aria-label="Installation and appearance">
                <div className="installation">
                  <div className="installation-heading">
                    <h2><Server size={14} />Installation</h2>
                    <span>{host?.provider_label.toUpperCase()}</span>
                  </div>
                  <MaterialPlate
                    title={window.location.hostname}
                    label="ONE /"
                    detail="DASHBOARD"
                    left={<>DOMAIN / {host?.domain || "—"}</>}
                    right={<>PUBLIC IPv4 / {host?.public_ip || "—"}</>}
                  />
                  <div className="installation-foot">
                    <span>License · Apache-2.0</span>
                    <Link href="/docs/">One documentation <ArrowUpRight size={12} /></Link>
                  </div>
                </div>
                <MaterialControls title="Appearance" {...appearance} />
              </section>
              {host?.error && <div className="alert error">{host.error}</div>}
              <SteelPanel className="fleet-panel" label="SSH access">
                <SectionHead
                  number="01"
                  title="SSH access"
                  note={`${keys.length} approved ${keys.length === 1 ? "key" : "keys"}`}
                />
                <div className="cli-onboarding">
                  <div>
                    <h3>Connect this computer</h3>
                    <p className="muted small">Run this command, then approve the code and public key in your browser. {gateway?.authority
                      ? <>Return to the terminal to enable hostname SSH, or run <code>one ssh-config install</code> later.</>
                      : "One creates a local key if needed."}</p>
                  </div>
                  <div className="code-copy">
                    <code>{loginCommand}</code>
                    <Copy
                      value={loginCommand}
                      label="Copy CLI login command"
                    />
                  </div>
                </div>
                {gateway?.authority && (
                  <div className="credential-row">
                    <ShieldCheck size={16} />
                    <div><strong>Fleet host authority</strong><code>{gateway.authority}</code></div>
                  </div>
                )}
                {!keys.length && (
                  <p className="section-description">
                    No approved devices yet.
                  </p>
                )}
                {keys.map((k) => (
                  <div className="credential-row" key={k.id}>
                    <KeyRound size={16} />
                    <div>
                      <strong>
                        {k.name}
                        {gateway?.authority && <small>
                          {gateway.sessions.filter(s => s.device === k.id).length} active · {tokens.filter(t => t.key_id === k.id && gateway.last[t.id]).map(t => gateway.last[t.id]).sort().reverse().map(date)[0] || "Never connected"}
                        </small>}
                      </strong>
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
                  <div className="access-status-list" data-single={vms.length === 1}>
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
                <p className="section-description key-policy">
                  Keys apply to every machine. {gateway?.authority ? "Revocation closes active tunnels. Detached processes may continue." : "Revoking a key blocks new connections now or at next start for stopped machines. Existing sessions stay open."}
                </p>
                <details className="manual-key">
                  <summary>Add a public key manually</summary>
                  <form
                    className="settings-form key-form"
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
                        rows={2}
                      />
                    </label>
                    <Button kind="dark" disabled={submitting}>
                      <Plus size={15} />
                      Add SSH key
                    </Button>
                  </form>
                </details>
              </SteelPanel>
              <SteelPanel className="fleet-panel" label="API tokens">
                <SectionHead
                  number="02"
                  title="API tokens"
                  note={`${tokens.length} ${tokens.length === 1 ? "token" : "tokens"}`}
                />
                <div className="token-setup">
                  <p>Tokens can manage machines and outbound credentials. Only the owner dashboard can issue tokens or approve SSH keys. Each token appears once. Revocation takes effect immediately.</p>
                  <form
                    className="token-form"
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
                    <Button disabled={submitting}>
                      <Plus size={15} />
                      Create token
                    </Button>
                  </form>
                </div>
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
              </SteelPanel>
              {host && <SharedCredentialsPanel guestGrants={!!host.credential_egress} onNotice={setNotice} />}
              {session.password_configured && (
                <SteelPanel className="fleet-panel account-security" label="Account security">
                  <SectionHead number={host ? "04" : "03"} title="Account security" note="Owner" />
                  <OwnerAuth session={session} manage onDone={async () => setSession(await api<Session>("/session"))} />
                  <p className="section-description">Both actions sign out all browsers and revoke CLI and API tokens. Manage SSH keys separately above.</p>
                  <form className="settings-form account-form" onSubmit={e => {
                    const button = (e.nativeEvent as SubmitEvent).submitter as HTMLButtonElement;
                    const change = button?.value !== "logout-all";
                    const form = e.currentTarget;
                    void runForm(e, async data => {
                      await api(change ? "/password" : "/logout-all", "POST", {
                        current_password: data.get("current_password"),
                        ...(change ? { new_password: data.get("new_password") } : {}),
                      });
                      form.reset();
                      setNewToken("");
                      setSession(await api<Session>("/session"));
                    });
                  }}>
                    <label>Current password<input type="password" name="current_password" autoComplete="current-password" required /></label>
                    <label>New password<input type="password" name="new_password" autoComplete="new-password" minLength={12} /></label>
                    <Button kind="dark" value="password" disabled={submitting}>Change password</Button>
                    <Button kind="dark" value="logout-all" formNoValidate disabled={submitting}>Sign out everywhere</Button>
                  </form>
                </SteelPanel>
              )}
            </div>
          )}
          <footer className="content-footer">
            {tab !== "settings" && (
              <Link href="/docs/">
                One documentation <ArrowUpRight size={12} />
              </Link>
            )}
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
                }, { Prefer: "wait=1" });
                setOps((prev) => [...prev, op]);
                setCreating(false);
                setNotice(op.status === "succeeded" ? "Machine created" :
                  op.status === "failed" ? op.error || "Machine creation failed" : "Machine creation queued");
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
                {window.location.port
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
