import Link from "next/link";
import { ArrowRight, Cpu, Globe2, KeyRound, Layers3, Monitor, Network, Server, SlidersHorizontal } from "lucide-react";
import { PageHeading, SteelPanel } from "../../design-system/composition";
import { references, starts, tasks } from "./guide-content";
import s from "./docs.module.css";

export const metadata = {
  title: "Documentation · One",
  description: "Get your first VM running and learn how to manage your personal fleet.",
};

const icons = { demo: Monitor, firecracker: Cpu, "self-host": Server, machines: SlidersHorizontal, credentials: KeyRound, cloudflare: Globe2, providers: Layers3, networking: Network };

export default function Documentation() {
  return (
    <>
      <PageHeading context="ONE DOCUMENTATION" title="Get started" description="Choose where to run One. Each guide takes you from setup to a working machine." />
      <div className={s.choices}>
        {starts.map(guide => {
          const Icon = icons[guide.slug as keyof typeof icons];
          return (
            <SteelPanel key={guide.slug}>
              <Link href={`/docs/${guide.slug}/`} className={s.card}>
                <Icon size={20} className={s.cardIcon} aria-hidden="true" />
                <h2>{guide.title}</h2>
                <p>{guide.description}</p>
                <span className={s.cardFoot}>{guide.steps.length} steps <ArrowRight size={16} /></span>
              </Link>
            </SteelPanel>
          );
        })}
      </div>
      {[
        { title: "Deployment reference", entries: references },
        { title: "Work with your fleet", entries: tasks },
      ].map(({ title, entries }) => (
        <section key={title}>
          <h2 className={s.sectionTitle}>{title}</h2>
          <SteelPanel label={title}>
            {entries.map(guide => {
              const Icon = icons[guide.slug as keyof typeof icons];
              return (
                <Link key={guide.slug} className={s.task} href={`/docs/${guide.slug}/`}>
                  <Icon size={18} aria-hidden="true" />
                  <div><h3>{guide.title}</h3><p>{guide.description}</p></div>
                  <ArrowRight size={16} aria-hidden="true" />
                </Link>
              );
            })}
          </SteelPanel>
        </section>
      ))}
    </>
  );
}
