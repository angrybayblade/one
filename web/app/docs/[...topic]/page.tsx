import Link from "next/link";
import { notFound } from "next/navigation";
import { ArrowLeft, ArrowRight, ChevronRight, ListChecks } from "lucide-react";
import { PageHeading, SteelPanel } from "../../../design-system/composition";
import { guides, stepUrl } from "../guide-content";
import s from "../docs.module.css";

type Params = { params: Promise<{ topic: string[] }> };

export const dynamicParams = false;

export function generateStaticParams() {
  return guides.flatMap(guide => guide.steps.map(step => ({
    topic: step.slug ? [guide.slug, step.slug] : [guide.slug],
  })));
}

function resolveStep(topic: string[]) {
  const guide = guides.find(entry => entry.slug === topic[0]);
  if (!guide || topic.length > 2) notFound();
  const index = guide.steps.findIndex(step => step.slug === (topic[1] ?? ""));
  if (index < 0) notFound();
  return { guide, index, step: guide.steps[index] };
}

export async function generateMetadata({ params }: Params) {
  const { guide, step } = resolveStep((await params).topic);
  return { title: `${step.title} · ${guide.title} · One`, description: guide.description };
}

export default async function GuidePage({ params }: Params) {
  const { guide, index, step } = resolveStep((await params).topic);
  const next = guide.steps[index + 1];
  const stepCount = `${guide.resume ? "Topic" : "Step"} ${index + 1} of ${guide.steps.length}`;
  const links = (
    <>
      <ol>
        {guide.steps.map((item, i) => (
          <li key={item.slug}><Link href={stepUrl(guide, i)} aria-current={i === index ? "step" : undefined}>
            <span>{i + 1}</span>{item.title}
          </Link></li>
        ))}
      </ol>
      {guide.resume && (
        <Link className={s.resume} href={guide.resume.href}>
          <ArrowLeft size={14} />{guide.resume.label}
        </Link>
      )}
    </>
  );
  return (
    <>
      <Link href="/docs/" className={s.back}><ArrowLeft size={13} /> All guides</Link>
      <PageHeading context="ONE DOCUMENTATION" title={guide.title} description={guide.description} />
      <div className={s.reader}>
        <nav aria-label="In this guide" className={s.contents}>
          <div className={s.desktopIndex}><h2>In this guide</h2>{links}</div>
          <details key={stepUrl(guide, index)} className={s.mobileIndex}>
            <summary>In this guide <span>{stepCount}</span><ChevronRight size={14} aria-hidden="true" /></summary>
            <div className={s.mobileLinks}>{links}</div>
          </details>
        </nav>
        <SteelPanel label={step.title} className={s.article}>
          <div className={s.articleHead}><span>{stepCount}</span><h2>{step.title}</h2></div>
          <div className={s.prose}>{step.content}</div>
          <div className={s.check}><ListChecks size={18} aria-hidden="true" /><div><h3>What you should see</h3><p>{step.expect}</p></div></div>
          <details key={step.slug} className={s.help}>
            <summary><ChevronRight size={14} aria-hidden="true" />Troubleshooting</summary>
            <p>{step.trouble}</p>
          </details>
          <nav aria-label="Guide steps" className={s.stepNav}>
            <Link href={index ? stepUrl(guide, index - 1) : "/docs/"}><ArrowLeft size={14} />{index ? "Previous" : "All guides"}</Link>
            <Link href={next ? stepUrl(guide, index + 1) : guide.resume?.href ?? "/docs/"}>{next ? next.title : guide.resume?.label ?? "Back to all guides"}<ArrowRight size={15} /></Link>
          </nav>
        </SteelPanel>
      </div>
    </>
  );
}
