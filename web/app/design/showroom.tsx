"use client";

import {
  createContext,
  useContext,
  useCallback,
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import {
  ArrowDown,
  ArrowRight,
  ArrowUpRight,
  Box,
  Check,
  ChevronDown,
  ChevronRight,
  Circle,
  Copy,
  Cpu,
  Ellipsis,
  Globe,
  HardDrive,
  Layers,
  LockKeyhole,
  MemoryStick,
  Minus,
  Pause,
  Play,
  Plus,
  Power,
  RotateCcw,
  Search,
  Settings2,
  ShieldCheck,
  SlidersHorizontal,
  Terminal,
  Trash2,
  TriangleAlert,
  X,
} from "lucide-react";
import {
  SteelSurface,
  type RendererState,
  type SteelSettings,
} from "../../design-system/steel-surface";
import Link from "next/link";
import { useRouter } from "next/navigation";
import s from "./steel.module.css";
import {
  PageHeading,
  ResourceStrip,
  StatusLight as LED,
} from "../../design-system/composition";
import {
  Button as MetalButton,
  FinishPicker,
  LogoMark,
} from "../../design-system/components";
import {
  APPROVED_MATERIAL,
  DESIGN_SYSTEM_VERSION,
} from "../../design-system/tokens";

const defaults: SteelSettings = { ...APPROVED_MATERIAL };
const colors = [
  { name: "Carbon", hex: "#0B0D0F", usage: "Canvas" },
  { name: "Graphite", hex: "#181B1E", usage: "Surfaces" },
  { name: "Iron", hex: "#30353A", usage: "Raised" },
  { name: "Nickel", hex: "#777F87", usage: "Secondary" },
  { name: "Steel", hex: "#BCC3CA", usage: "Controls" },
  { name: "Frost", hex: "#EDF0F2", usage: "Primary text" },
];
type Machine = {
  name: string;
  address: string;
  state: "running" | "stopped";
  cpu: number;
  ram: string;
  disk: number;
  visibility: "private" | "public";
};
const initialMachines: Machine[] = [
  {
    name: "atlas",
    address: "10.42.0.101",
    state: "running",
    cpu: 2,
    ram: "4 GiB",
    disk: 30,
    visibility: "private",
  },
  {
    name: "forge",
    address: "10.42.0.102",
    state: "stopped",
    cpu: 4,
    ram: "8 GiB",
    disk: 60,
    visibility: "private",
  },
  {
    name: "relay",
    address: "10.42.0.103",
    state: "running",
    cpu: 1,
    ram: "2 GiB",
    disk: 20,
    visibility: "public",
  },
];
function SectionHead({
  number,
  title,
  note,
}: {
  number: string;
  title: string;
  note?: string;
}) {
  return (
    <div className={s.sectionHead}>
      <div>
        <span className={s.sectionNumber}>{number}</span>
        <h2>{title}</h2>
      </div>
      {note && <span className={s.sectionNote}>{note}</span>}
    </div>
  );
}
function Engraving({ children }: { children: ReactNode }) {
  return <span className={s.engraving}>{children}</span>;
}

type Section = "foundation" | "components" | "composition";
const sections: Section[] = ["foundation", "components", "composition"];

function useShowroomState() {
  const [settings, setSettings] = useState<SteelSettings>(defaults);
  const [machines, setMachines] = useState<Machine[]>(initialMachines);
  return { settings, setSettings, machines, setMachines };
}

const ShowroomContext = createContext<ReturnType<
  typeof useShowroomState
> | null>(null);

export function ShowroomLayout({ children }: { children: ReactNode }) {
  const state = useShowroomState();
  return (
    <ShowroomContext.Provider value={state}>
      {children}
    </ShowroomContext.Provider>
  );
}

export function Showroom({ section }: { section?: Section }) {
  const state = useContext(ShowroomContext);
  if (!state) throw new Error("Showroom requires its design layout");
  const { settings, setSettings, machines, setMachines } = state;
  const router = useRouter();
  useEffect(() => {
    const legacy = sections.find((name) => window.location.hash === "#" + name);
    if (!section && legacy) router.replace(`/design/${legacy}/`);
  }, [section, router]);

  const root = useRef<HTMLDivElement>(null);
  const menuArea = useRef<HTMLDivElement>(null);
  const dialog = useRef<HTMLDialogElement>(null);
  const [renderer, setRenderer] = useState<RendererState>("starting");
  const [tab, setTab] = useState("Overview");
  const [privateApp, setPrivateApp] = useState(true);
  const [cpu, setCPU] = useState(2);
  const [disk, setDisk] = useState(30);
  const [toast, setToast] = useState("");
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState("all");
  const [selected, setSelected] = useState<string[]>([]);
  const [ascending, setAscending] = useState(true);
  const [menu, setMenu] = useState(false);
  const [copied, setCopied] = useState(false);
  const onRenderer = useCallback(
    (state: RendererState) => setRenderer(state),
    [],
  );
  useEffect(() => {
    if (!toast) return;
    const timer = setTimeout(() => setToast(""), 3500);
    return () => clearTimeout(timer);
  }, [toast]);
  useEffect(() => {
    if (!menu) return;
    const close = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        setMenu(false);
        menuArea.current
          ?.querySelector<HTMLButtonElement>('[aria-haspopup="menu"]')
          ?.focus();
      }
    };
    const outside = (e: PointerEvent) => {
      if (!menuArea.current?.contains(e.target as Node)) setMenu(false);
    };
    const first =
      menuArea.current?.querySelector<HTMLButtonElement>('[role="menuitem"]');
    first?.focus();
    document.addEventListener("keydown", close);
    document.addEventListener("pointerdown", outside);
    return () => {
      document.removeEventListener("keydown", close);
      document.removeEventListener("pointerdown", outside);
    };
  }, [menu]);
  const visible = machines
    .filter(
      (m) =>
        m.name.includes(query.toLowerCase()) &&
        (filter === "all" || m.state === filter),
    )
    .sort((a, b) =>
      ascending ? a.name.localeCompare(b.name) : b.name.localeCompare(a.name),
    );
  const updateSettings = (patch: Partial<SteelSettings>) =>
    setSettings((value) => ({ ...value, ...patch }));
  const openDialog = () => {
    setMenu(false);
    dialog.current?.showModal();
  };
  const notify = (text: string) => setToast(text);
  const copy = async (value: string) => {
    try {
      await navigator.clipboard.writeText(value);
      notify("Color value copied");
    } catch {
      notify(value);
    }
  };
  const check = (name: string) =>
    setSelected((old) =>
      old.includes(name) ? old.filter((n) => n !== name) : [...old, name],
    );

  return (
    <div
      ref={root}
      className={`one-system ${s.lab}`}
      data-renderer={renderer}
      data-design-version={DESIGN_SYSTEM_VERSION}
      data-finish={settings.finish}
    >
      <SteelSurface root={root} settings={settings} onState={onRenderer} />
      <div className={s.content}>
        <header className={s.masthead}>
          <Link href="/machines/" className={s.brand} aria-label="One console">
            <LogoMark />
            <span>
              one<span className={s.brandDot}>.</span>
            </span>
          </Link>
          <div className={s.mastheadDivider} />
          <Link href="/design/" className={s.labLabel}>
            DESIGN / SYSTEM
          </Link>
          <span className={s.revision}>V1.0</span>
          <nav aria-label="Design sections">
            {sections.map((name) => (
              <Link
                key={name}
                href={`/design/${name}/`}
                aria-current={section === name ? "page" : undefined}
              >
                {name[0].toUpperCase() + name.slice(1)}
              </Link>
            ))}
          </nav>
          <Link href="/machines/" className={s.backLink}>
            Back to console
            <ArrowUpRight size={13} />
          </Link>
        </header>

        <main className={s.main}>
          <PageHeading
            context="ONE INTERFACE SYSTEM"
            qualifier="MATERIAL STUDY 01"
            title={
              section
                ? section[0].toUpperCase() + section.slice(1)
                : "Graphite & steel"
            }
            description={
              section === "foundation"
                ? "Material finishes and the graphite color palette."
                : section === "components"
                  ? "Controls, typography, navigation, and overlays."
                  : section === "composition"
                    ? "A sample fleet, system feedback, and layout details."
                    : "A quieter kind of precision. Brushed metal, cut edges, and room for the work."
            }
          >
            <div className={s.reviewBadge}>
              <span className={s.reviewDot} />
              <div>
                <strong>Approved baseline</strong>
                <span>Shared with the main console</span>
              </div>
              <span className={s.reviewVersion}>v{DESIGN_SYSTEM_VERSION}</span>
            </div>
          </PageHeading>

          {(!section || section === "foundation") && (
            <>
              <section
                className={s.foundation}
                aria-label="Material foundation"
              >
                <div className={s.specimenArea}>
                  <SectionHead
                    number="01"
                    title="Material language"
                    note="STAINLESS / SATIN / BRUSHED"
                  />
                  <div className={s.specimen} data-steel="silver">
                    <div className={s.registrationTL} />
                    <div className={s.registrationTR} />
                    <div className={s.registrationBL} />
                    <div className={s.registrationBR} />
                    <div className={s.specimenTop}>
                      <span>ONE /</span>
                      <span>SURFACE NO. 004</span>
                    </div>
                    <div className={s.specimenTitle}>Built on metal.</div>
                    <div className={s.specimenBottom}>
                      <span>Fe / Cr / Ni</span>
                      <span>
                        <ArrowRight size={18} /> DIRECTIONAL BRUSH
                      </span>
                      <span>SS—01</span>
                    </div>
                  </div>
                  <div className={s.materialFoot}>
                    <span>
                      <span className={s.smallCross}>+</span> Even finish. A
                      continuous grain.
                    </span>
                    <span>
                      A consistent finish at every angle{" "}
                      <ArrowUpRight size={12} />
                    </span>
                  </div>
                </div>
                <aside
                  className={s.controls}
                  data-steel="graphite"
                  aria-label="Material controls"
                >
                  <div className={s.controlHead}>
                    <h2>
                      <SlidersHorizontal size={13} />
                      Material controls
                    </h2>
                    <button
                      className="icon-button"
                      aria-label="Reset material controls"
                      title="Reset material controls"
                      onClick={() => setSettings(defaults)}
                    >
                      <RotateCcw size={12} />
                    </button>
                  </div>
                  <FinishPicker
                    className={s.finishSwitch}
                    value={settings.finish}
                    onChange={(finish) => updateSettings({ finish })}
                  />
                  <div className={s.sliders}>
                    {(
                      [
                        {
                          key: "roughness",
                          label: "Roughness",
                          min: 0.15,
                          max: 0.9,
                        },
                        {
                          key: "grain",
                          label: "Brush depth",
                          min: 0,
                          max: 1.5,
                        },
                      ] as const
                    ).map((control) => (
                      <label
                        key={control.key}
                        htmlFor={`steel-control-${control.key}`}
                      >
                        <span>
                          {control.label}
                          <output>{settings[control.key].toFixed(2)}</output>
                        </span>
                        <input
                          type="range"
                          min={control.min}
                          max={control.max}
                          step="0.01"
                          id={`steel-control-${control.key}`}
                          value={settings[control.key]}
                          onChange={(e) =>
                            updateSettings({
                              [control.key]: Number(e.target.value),
                            })
                          }
                        />
                      </label>
                    ))}
                  </div>
                  <div className={s.renderer}>
                    <span
                      className={`${s.rendererDot} ${renderer === "webgl" ? s.rendererLive : ""}`}
                    />
                    <span>
                      {renderer === "webgl"
                        ? "WebGL material renderer"
                        : renderer === "starting"
                          ? "Preparing material renderer"
                          : "Static material fallback"}
                    </span>
                    <span>{renderer === "webgl" ? "GL" : "CSS"}</span>
                  </div>
                </aside>
              </section>

              <section className={s.paletteSection} aria-label="Color system">
                <SectionHead
                  number="02"
                  title="The graphite spectrum"
                  note="NEUTRAL BY DESIGN"
                />
                <div className={s.palette}>
                  {colors.map((color, i) => (
                    <button
                      key={color.name}
                      className={s.colorChip}
                      aria-label={`Copy ${color.name} ${color.hex}`}
                      onClick={() => copy(color.hex)}
                    >
                      <span
                        className={s.colorSwatch}
                        style={{ background: color.hex }}
                      >
                        <span>{String(i + 1).padStart(2, "0")}</span>
                        <Copy size={11} />
                      </span>
                      <span className={s.colorLabel}>
                        {color.name}
                        <code>{color.hex}</code>
                      </span>
                      <small>{color.usage}</small>
                    </button>
                  ))}
                </div>
              </section>
            </>
          )}
          {(!section || section === "components") && (
            <>
              <div className={s.componentsIntro}>
                <div>
                  <span className={s.overline}>COMPONENT LIBRARY</span>
                  <h2>Cut from the same sheet.</h2>
                </div>
                <span className={s.interactionHint}>
                  <Circle size={7} />
                  Interactive specimens · local state only
                </span>
              </div>
              <div className={s.componentGrid}>
                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="03"
                    title="Actions"
                    note="32 PX / 4 PX RADIUS"
                  />
                  <div className={s.panelBody}>
                    <div className={s.buttonRow}>
                      <MetalButton kind="silver" onClick={openDialog}>
                        <Plus size={13} />
                        Provision VM
                      </MetalButton>
                      <MetalButton
                        onClick={() => notify("Secondary action selected")}
                      >
                        <Settings2 size={12} />
                        Configure
                      </MetalButton>
                      <MetalButton
                        kind="ghost"
                        onClick={() => notify("Preview dismissed")}
                      >
                        Cancel
                        <ArrowRight size={12} />
                      </MetalButton>
                    </div>
                    <div className={s.sampleLabel}>
                      EVERY STATE HAS A WEIGHT
                    </div>
                    <div className={s.buttonRow}>
                      <MetalButton
                        className={s.hoverSample}
                        onClick={() => notify("Hover specimen selected")}
                      >
                        Hover
                      </MetalButton>
                      <MetalButton
                        aria-pressed="true"
                        className={s.pressedSample}
                        onClick={() => notify("Pressed specimen selected")}
                      >
                        Pressed
                      </MetalButton>
                      <MetalButton disabled>Unavailable</MetalButton>
                      <MetalButton
                        kind="danger"
                        onClick={() =>
                          notify(
                            "Destructive action preview · no data was deleted",
                          )
                        }
                      >
                        <Trash2 size={12} />
                        Delete
                      </MetalButton>
                    </div>
                    <div className={s.hairline} />
                    <div className={s.toolRow}>
                      <div className={s.iconGroup} role="group" aria-label="Preview machine actions">
                        <button
                          className="icon-button"
                          aria-label="Start preview"
                          onClick={() => notify("Start action preview")}
                        >
                          <Play size={12} />
                        </button>
                        <button
                          className="icon-button"
                          aria-label="Pause preview"
                          onClick={() => notify("Pause action preview")}
                        >
                          <Pause size={12} />
                        </button>
                        <button
                          className="icon-button"
                          aria-label="Power preview"
                          onClick={() => notify("Power action preview")}
                        >
                          <Power size={12} />
                        </button>
                      </div>
                      <span className={s.toolNote}>
                        32 px action targets.
                      </span>
                      <button
                        className={s.smallButton}
                        onClick={() => notify("Compact action selected")}
                      >
                        Compact
                        <ChevronRight size={11} />
                      </button>
                    </div>
                  </div>
                </section>

                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="04"
                    title="Inputs & controls"
                    note="RECESSED / PRECISE"
                  />
                  <div className={s.panelBody}>
                    <div className={s.formRow}>
                      <label className={s.formField}>
                        Machine name
                        <div className={s.inputShell}>
                          <Box size={12} />
                          <input
                            aria-label="Specimen machine name"
                            placeholder="my-next-machine"
                            defaultValue="atlas"
                          />
                          <span>.one.xyz</span>
                        </div>
                      </label>
                      <label className={s.formField}>
                        Image
                        <div className={s.selectShell}>
                          <select aria-label="Specimen operating system">
                            <option>Debian 13</option>
                            <option>Ubuntu 24.04</option>
                          </select>
                          <ChevronDown size={12} />
                        </div>
                      </label>
                    </div>
                    <div className={s.formRow}>
                      <label className={s.formField}>
                        CPU cores
                        <div className={s.stepper}>
                          <button
                            aria-label="Decrease CPU"
                            onClick={() => setCPU(Math.max(1, cpu - 1))}
                            disabled={cpu === 1}
                          >
                            <Minus size={12} />
                          </button>
                          <output aria-live="polite">
                            {cpu}
                            <span>vCPU</span>
                          </output>
                          <button
                            aria-label="Increase CPU"
                            onClick={() => setCPU(Math.min(16, cpu + 1))}
                            disabled={cpu === 16}
                          >
                            <Plus size={12} />
                          </button>
                        </div>
                      </label>
                      <div className={s.privateControl}>
                        <span>
                          <LockKeyhole size={12} />
                          {privateApp ? "Private access" : "Public access"}
                        </span>
                        <button
                          className={s.toggle}
                          role="switch"
                          aria-label="Private app access"
                          aria-checked={privateApp}
                          onClick={() => setPrivateApp(!privateApp)}
                        >
                          <span />
                        </button>
                      </div>
                    </div>
                    <label className={s.diskControl}>
                      <span>
                        <HardDrive size={12} />
                        Persistent disk
                        <output>
                          {disk} <span>GiB</span>
                        </output>
                      </span>
                      <input
                        aria-label="Specimen disk size"
                        type="range"
                        min="10"
                        max="100"
                        step="10"
                        value={disk}
                        onChange={(e) => setDisk(Number(e.target.value))}
                      />
                    </label>
                  </div>
                </section>

                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="05"
                    title="Navigation & overlays"
                    note="LAYERED / CONTAINED"
                  />
                  <div className={s.panelBody}>
                    <div
                      className={s.tabs}
                      role="tablist"
                      aria-label="Specimen navigation"
                    >
                      {["Overview", "Resources", "Network"].map((t) => (
                        <button
                          id={`steel-tab-${t}`}
                          key={t}
                          role="tab"
                          aria-selected={t === tab}
                          aria-controls="steel-tab-panel"
                          tabIndex={t === tab ? 0 : -1}
                          onKeyDown={(e) => {
                            const all = ["Overview", "Resources", "Network"];
                            if (
                              [
                                "ArrowLeft",
                                "ArrowRight",
                                "Home",
                                "End",
                              ].includes(e.key)
                            ) {
                              e.preventDefault();
                              const next =
                                e.key === "Home"
                                  ? 0
                                  : e.key === "End"
                                    ? 2
                                    : (all.indexOf(t) +
                                        (e.key === "ArrowRight" ? 1 : 2)) %
                                      3;
                              setTab(all[next]);
                              document
                                .getElementById(`steel-tab-${all[next]}`)
                                ?.focus();
                            }
                          }}
                          onClick={() => setTab(t)}
                        >
                          {t}
                          {t === "Network" && <span>2</span>}
                        </button>
                      ))}
                    </div>
                    <div
                      id="steel-tab-panel"
                      className={s.tabContent}
                      role="tabpanel"
                      aria-labelledby={`steel-tab-${tab}`}
                    >
                      <span>
                        {tab === "Overview"
                          ? "A machine. Everything in its place."
                          : tab === "Resources"
                            ? `${cpu} vCPU · 4 GiB memory · ${disk} GiB persistent disk`
                            : privateApp
                              ? "Owner-only HTTPS · outbound NAT enabled"
                              : "Public HTTPS · outbound NAT enabled"}
                      </span>
                      <ChevronRight size={12} />
                    </div>
                    <div className={s.overlayExamples}>
                      <div>
                        <Engraving>DIALOG</Engraving>
                        <p>A raised plate. A clear decision.</p>
                        <MetalButton onClick={openDialog}>
                          <Layers size={12} />
                          Open dialog
                          <ArrowUpRight size={11} />
                        </MetalButton>
                      </div>
                      <div className={s.menuArea} ref={menuArea}>
                        <Engraving>CONTEXT MENU</Engraving>
                        <p>Actions close to the object.</p>
                        <MetalButton
                          aria-haspopup="menu"
                          aria-expanded={menu}
                          onClick={() => setMenu(!menu)}
                        >
                          Machine actions
                          <Ellipsis size={14} />
                        </MetalButton>
                        {menu && (
                          <div
                            className={s.dropdown}
                            role="menu"
                            aria-label="Machine actions"
                            onKeyDown={(e) => {
                              const buttons = Array.from(
                                e.currentTarget.querySelectorAll<HTMLButtonElement>(
                                  '[role="menuitem"]',
                                ),
                              );
                              const index = buttons.indexOf(
                                document.activeElement as HTMLButtonElement,
                              );
                              if (
                                [
                                  "ArrowDown",
                                  "ArrowUp",
                                  "Home",
                                  "End",
                                ].includes(e.key)
                              ) {
                                e.preventDefault();
                                const next =
                                  e.key === "Home"
                                    ? 0
                                    : e.key === "End"
                                      ? buttons.length - 1
                                      : (index +
                                          (e.key === "ArrowDown" ? 1 : -1) +
                                          buttons.length) %
                                        buttons.length;
                                buttons[next]?.focus();
                              }
                              if (e.key === "Tab") setMenu(false);
                            }}
                          >
                            <button
                              role="menuitem"
                              onClick={() => {
                                notify("Restart action preview");
                                setMenu(false);
                              }}
                            >
                              <RotateCcw size={12} />
                              Restart<kbd>R</kbd>
                            </button>
                            <button
                              role="menuitem"
                              onClick={() => {
                                notify(
                                  "Connect preview: ssh -p 2201 fleet@atlas.one.xyz",
                                );
                                setMenu(false);
                              }}
                            >
                              <Terminal size={12} />
                              Connect<kbd>↵</kbd>
                            </button>
                            <div />
                            <button
                              role="menuitem"
                              onClick={() => {
                                notify(
                                  "Delete action preview · no data was deleted",
                                );
                                setMenu(false);
                              }}
                            >
                              <Trash2 size={12} />
                              Delete<span>⌫</span>
                            </button>
                          </div>
                        )}
                      </div>
                    </div>
                  </div>
                </section>

                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="06"
                    title="Type & indicators"
                    note="DM SANS / IBM PLEX MONO"
                  />
                  <div className={s.panelBody}>
                    <div className={s.typeSpecimen}>
                      <div>
                        <span className={s.typeAa}>Aa</span>
                        <div>
                          <strong>Quietly exact.</strong>
                          <p>Information first. Character in the details.</p>
                        </div>
                      </div>
                      <span className={s.typeScale}>28 / 14 / 12 / 10</span>
                    </div>
                    <div className={s.monoSpecimen}>
                      <span>atlas / 10.42.0.101</span>
                      <span>0123456789</span>
                    </div>
                    <div className={s.hairline} />
                    <div className={s.statusRow}>
                      <LED state="green">Running</LED>
                      <LED state="amber">Provisioning</LED>
                      <LED state="neutral">Stopped</LED>
                      <LED state="red">Failed</LED>
                    </div>
                    <div className={s.indicatorFoot}>
                      Color carries status. Steel carries the interface.
                    </div>
                  </div>
                </section>
              </div>
            </>
          )}
          {(!section || section === "composition") && (
            <>
              <section
                className={`${s.panel} ${s.fleetPanel}`}
                data-steel="graphite"
              >
                <SectionHead
                  number="07"
                  title="A fleet, composed"
                  note="INTERACTIVE / SAMPLE DATA"
                />
                <div className={s.fleetOverview}>
                  <div>
                    <h3>
                      Machines<span>{machines.length}</span>
                    </h3>
                    <span>Your own corner of the cloud.</span>
                  </div>
                  <MetalButton kind="silver" onClick={openDialog}>
                    <Plus size={12} />
                    Provision VM
                  </MetalButton>
                </div>
                <ResourceStrip
                  metrics={[
                    {
                      name: "CPU ALLOCATED",
                      icon: Cpu,
                      value: "7",
                      unit: "vCPU",
                      max: "16",
                      percent: 44,
                    },
                    {
                      name: "MEMORY ALLOCATED",
                      icon: MemoryStick,
                      value: "14",
                      unit: "GiB",
                      max: "32",
                      percent: 44,
                    },
                    {
                      name: "PERSISTENT STORAGE",
                      icon: HardDrive,
                      value: "110",
                      unit: "GiB",
                      max: "480",
                      percent: 23,
                    },
                  ]}
                />
                <div className={s.tableToolbar}>
                  <div className={s.search}>
                    <Search size={12} />
                    <input
                      aria-label="Search specimen machines"
                      value={query}
                      onChange={(e) => setQuery(e.target.value)}
                      placeholder="Find a machine…"
                    />
                    <kbd>/</kbd>
                  </div>
                  <span className={s.selectionCount}>
                    {selected.length > 0
                      ? `${selected.length} selected`
                      : "3 machines / 1 host"}
                  </span>
                  <div className={s.selectShell}>
                    <select
                      aria-label="Filter specimen machines"
                      value={filter}
                      onChange={(e) => setFilter(e.target.value)}
                    >
                      <option value="all">All statuses</option>
                      <option value="running">Running</option>
                      <option value="stopped">Stopped</option>
                    </select>
                    <ChevronDown size={11} />
                  </div>
                </div>
                <div className={s.tableScroll}>
                  <table className={s.table}>
                    <thead>
                      <tr>
                        <th>
                          <input
                            type="checkbox"
                            aria-label="Select all specimen machines"
                            checked={
                              visible.length > 0 &&
                              visible.every((m) => selected.includes(m.name))
                            }
                            onChange={(e) =>
                              setSelected(
                                e.target.checked
                                  ? visible.map((m) => m.name)
                                  : [],
                              )
                            }
                          />
                        </th>
                        <th>
                          <button onClick={() => setAscending(!ascending)}>
                            MACHINE
                            <ArrowDown
                              size={10}
                              style={{
                                transform: ascending
                                  ? undefined
                                  : "rotate(180deg)",
                              }}
                            />
                          </button>
                        </th>
                        <th>STATE</th>
                        <th>RESOURCES</th>
                        <th>ACCESS</th>
                        <th>SSH PORT</th>
                        <th>
                          <span className={s.visuallyHidden}>Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {visible.map((machine, i) => (
                        <tr
                          key={machine.name}
                          className={
                            selected.includes(machine.name)
                              ? s.selectedRow
                              : undefined
                          }
                        >
                          <td>
                            <input
                              type="checkbox"
                              aria-label={`Select ${machine.name}`}
                              checked={selected.includes(machine.name)}
                              onChange={() => check(machine.name)}
                            />
                          </td>
                          <td>
                            <div className={s.machineName}>
                              <span className={s.machineGlyph}>
                                <Box size={16} />
                              </span>
                              <div>
                                <strong>{machine.name}</strong>
                                <code>{machine.address}</code>
                              </div>
                            </div>
                          </td>
                          <td>
                            <LED
                              state={
                                machine.state === "running"
                                  ? "green"
                                  : "neutral"
                              }
                            >
                              {machine.state}
                            </LED>
                          </td>
                          <td>
                            <span className={s.resources}>
                              {machine.cpu} vCPU<span>/</span>
                              {machine.ram}
                              <span>/</span>
                              {machine.disk} GiB
                            </span>
                          </td>
                          <td>
                            <span className={s.access}>
                              {machine.visibility === "private" ? (
                                <LockKeyhole size={11} />
                              ) : (
                                <Globe size={11} />
                              )}{" "}
                              {machine.visibility}
                            </span>
                          </td>
                          <td>
                            <code className={s.port}>
                              {2201 +
                                initialMachines.findIndex(
                                  (m) => m.name === machine.name,
                                )}
                            </code>
                          </td>
                          <td>
                            <button
                              className="icon-button"
                              aria-label={`${machine.state === "running" ? "Stop" : "Start"} ${machine.name} preview`}
                              onClick={() => {
                                setMachines((old) =>
                                  old.map((m) =>
                                    m.name === machine.name
                                      ? {
                                          ...m,
                                          state:
                                            m.state === "running"
                                              ? "stopped"
                                              : "running",
                                        }
                                      : m,
                                  ),
                                );
                                notify(
                                  `${machine.name} ${machine.state === "running" ? "stopped" : "started"} · preview only`,
                                );
                              }}
                            >
                              {machine.state === "running" ? (
                                <Pause size={12} />
                              ) : (
                                <Play size={12} />
                              )}
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                  {visible.length === 0 && (
                    <div className={s.empty}>
                      No matching machines.
                      <button
                        onClick={() => {
                          setQuery("");
                          setFilter("all");
                        }}
                      >
                        Clear filters
                      </button>
                    </div>
                  )}
                </div>
                <div className={s.tableFoot}>
                  <span>
                    <span className={s.tinyDot} />
                    All changes stay in this showroom
                  </span>
                  <span>
                    <ShieldCheck size={11} />
                    Private by default
                  </span>
                </div>
              </section>

              <div className={s.bottomGrid}>
                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="08"
                    title="System feedback"
                    note="SIGNAL / RESTRAINT"
                  />
                  <div className={s.feedbackList}>
                    <div className={`${s.feedback} ${s.feedbackSuccess}`}>
                      <ShieldCheck size={15} />
                      <div>
                        <strong>Machine is ready</strong>
                        <span>Your SSH endpoint and disk are available.</span>
                      </div>
                      <span className={s.feedbackCode}>200</span>
                    </div>
                    <div className={`${s.feedback} ${s.feedbackWarning}`}>
                      <TriangleAlert size={15} />
                      <div>
                        <strong>Approaching memory capacity</strong>
                        <span>4 GiB remains available on this host.</span>
                      </div>
                      <span className={s.feedbackCode}>WARN</span>
                    </div>
                    <div className={`${s.feedback} ${s.feedbackError}`}>
                      <Circle size={14} />
                      <div>
                        <strong>Provisioning interrupted</strong>
                        <span>Your existing machines are still running.</span>
                      </div>
                      <button
                        onClick={() => notify("Retry queued · preview only")}
                      >
                        Retry
                        <ArrowRight size={11} />
                      </button>
                    </div>
                  </div>
                </section>
                <section className={s.panel} data-steel="graphite">
                  <SectionHead
                    number="09"
                    title="The smaller details"
                    note="DENSITY / RHYTHM"
                  />
                  <div className={s.detailsBody}>
                    <div className={s.spacingDemo}>
                      {[4, 8, 12, 16, 24, 32].map((n) => (
                        <div key={n}>
                          <span style={{ height: n }} />
                          <code>{n}</code>
                        </div>
                      ))}
                      <div>
                        <Engraving>4 PX BASE</Engraving>
                        <span>One measured rhythm.</span>
                      </div>
                    </div>
                    <div className={s.hairline} />
                    <div className={s.detailTokens}>
                      <div>
                        <span>Corner radius</span>
                        <code>4 px</code>
                      </div>
                      <div>
                        <span>Control height</span>
                        <code>32 px</code>
                      </div>
                      <div>
                        <span>Table row</span>
                        <code>56 px</code>
                      </div>
                      <div>
                        <span>Panel gutter</span>
                        <code>16 px</code>
                      </div>
                    </div>
                    <div className={s.shortcut}>
                      <Terminal size={12} />
                      <code>one up my-next-idea</code>
                      <button
                        aria-label="Copy specimen command"
                        onClick={async () => {
                          try {
                            await navigator.clipboard.writeText(
                              "one up my-next-idea",
                            );
                            setCopied(true);
                            setTimeout(() => setCopied(false), 1800);
                            notify("Command copied");
                          } catch {
                            notify("one up my-next-idea");
                          }
                        }}
                      >
                        {copied ? <Check size={11} /> : <Copy size={11} />}
                      </button>
                    </div>
                  </div>
                </section>
              </div>
            </>
          )}
          <footer className={s.footer}>
            <span>
              <span className={s.smallCross}>+</span>ONE / DESIGN ENGINEERING
            </span>
            <span>Graphite foundation. Stainless expression.</span>
            <Link href={section ? "/design/" : "/design/foundation/"}>
              {section ? "Showroom overview" : "Foundation"}
              <ArrowUpRight size={11} />
            </Link>
          </footer>
        </main>
      </div>

      <dialog
        ref={dialog}
        aria-labelledby="steel-provision-title"
        className={s.dialog}
        onClick={(e) => {
          if (e.target === e.currentTarget) dialog.current?.close();
        }}
      >
        <div className={s.dialogHeader}>
          <span>
            <span className={s.tinyDot} />
            PROVISION / NEW MACHINE
          </span>
          <button
            aria-label="Close provision dialog"
            onClick={() => dialog.current?.close()}
          >
            <X size={15} />
          </button>
        </div>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            const data = new FormData(e.currentTarget);
            notify(`${data.get("name")} provisioned · design preview only`);
            dialog.current?.close();
          }}
        >
          <div className={s.dialogTitle}>
            <span className={s.dialogGlyph}>
              <Box size={24} />
            </span>
            <h2 id="steel-provision-title">A machine of your own.</h2>
            <p>Everything you need. Precisely where it belongs.</p>
          </div>
          <label className={s.formField}>
            Machine name
            <div className={s.inputShell}>
              <input
                name="name"
                aria-label="New preview machine name"
                placeholder="my-next-machine"
                required
                pattern="[a-z0-9][a-z0-9-]*"
                defaultValue="new-machine"
              />
              <span>.one.xyz</span>
            </div>
          </label>
          <div className={s.dialogResources}>
            <div>
              <Cpu size={14} />
              <strong>{cpu} vCPU</strong>
              <span>COMPUTE</span>
            </div>
            <div>
              <MemoryStick size={14} />
              <strong>4 GiB</strong>
              <span>MEMORY</span>
            </div>
            <div>
              <HardDrive size={14} />
              <strong>{disk} GiB</strong>
              <span>STORAGE</span>
            </div>
          </div>
          <div className={s.dialogNotice}>
            <LockKeyhole size={12} />
            Private HTTPS · Persistent disk · Managed network
          </div>
          <div className={s.dialogActions}>
            <span>Design preview only</span>
            <MetalButton type="button" onClick={() => dialog.current?.close()}>
              Cancel
            </MetalButton>
            <MetalButton kind="silver" type="submit">
              <Plus size={12} />
              Provision VM
            </MetalButton>
          </div>
        </form>
      </dialog>
      {toast && (
        <div className={s.toast} role="status">
          <Check size={13} />
          <span>{toast}</span>
          <button
            aria-label="Dismiss notification"
            onClick={() => setToast("")}
          >
            <X size={12} />
          </button>
        </div>
      )}
    </div>
  );
}
