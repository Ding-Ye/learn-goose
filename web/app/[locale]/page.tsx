import Link from "next/link";
import { notFound } from "next/navigation";
import { CURRICULUM, chapterTitle, type Locale } from "@/lib/curriculum";

export default async function Landing({
  params,
}: {
  params: Promise<{ locale: string }>;
}) {
  const { locale } = await params;
  if (locale !== "zh" && locale !== "en") notFound();
  const l = locale as Locale;

  const intro = l === "zh" ? INTRO_ZH : INTRO_EN;
  const ctaLabel = l === "zh" ? "从 s01 开始 →" : "Start at s01 →";

  return (
    <article className="prose-doc">
      <h1>learn-goose</h1>
      <p className="text-[var(--fg-muted)]">
        {l === "zh"
          ? "用 Go 从零重写 goose 的 Rust agent 引擎，每一章末尾对照上游 Rust 源码。"
          : "A Go re-implementation of goose's Rust agent engine, built up one mechanism at a time — each chapter ends with a reading of the upstream Rust source."}
      </p>

      {intro.map((p, i) => (
        <p key={i}>{p}</p>
      ))}

      <p>
        <Link
          href={`/${l}/s/s01-minimum-agent-loop`}
          className="inline-block mt-2 px-4 py-2 rounded border border-[var(--accent-soft)] hover:border-[var(--accent)]"
        >
          {ctaLabel}
        </Link>
      </p>

      <h2>{l === "zh" ? "课程" : "Curriculum"}</h2>
      <ul>
        {CURRICULUM.map((c) => (
          <li key={c.slug}>
            <span className="font-mono text-[var(--fg-muted)] mr-2">
              {c.num}
            </span>
            {c.available ? (
              <Link href={`/${l}/s/${c.slug}`}>{chapterTitle(c, l)}</Link>
            ) : (
              <span className="text-[var(--fg-muted)]">
                {chapterTitle(c, l)}{" "}
                <span className="text-xs">
                  ({l === "zh" ? "未发布" : "not yet"})
                </span>
              </span>
            )}
          </li>
        ))}
      </ul>
    </article>
  );
}

const INTRO_ZH = [
  "这个仓库不教你「怎么用」 goose，而是教你「它的 agent 引擎怎么从零长出来」。goose 是 block 用 Rust 写的开源 AI agent 框架，本仓库用 Go 把它最核心的引擎一块一块重写出来。",
  "每一章只加一个机制：从最小的 Agent 回合循环开始，逐步加上消息与内容类型、Provider 抽象与流式、系统提示词模板、MCP 扩展客户端、工具分发与审批、会话持久化、上下文压缩，最后到 Recipe 配方系统。十章读完，goose 引擎不再是一团黑魔法。",
  "Go 实现是教学骨架，goose 上游是 Rust 生产实现。每一章末尾的「上游源码阅读」把两边对照起来——你能从精简的 Go mini 版顺着指针，读进 crates/goose/src/ 里真正的 Rust 代码。",
];

const INTRO_EN = [
  "This repo does not teach you how to *use* goose — it teaches you how its agent engine grows from scratch. goose is block's open-source AI agent framework written in Rust; here we re-implement its core engine in Go, one mechanism at a time.",
  "Each chapter adds exactly one mechanism: starting from the minimum agent reply loop, then message & content types, the streaming Provider abstraction, system-prompt templating, the MCP extension client, tool dispatch and approval, session persistence, context compaction, and finally the Recipe system. After ten chapters, the goose engine stops being black magic.",
  "Go is the teaching skeleton; the upstream Rust is the production implementation. The 'Upstream Source Reading' section at the end of every chapter bridges the two — you follow the pointers from the small Go mini version straight into the real Rust code under crates/goose/src/.",
];
