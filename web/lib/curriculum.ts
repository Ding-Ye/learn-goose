// The locked curriculum from the plan. SessionNav and the landing page both
// read from this single source of truth. Slugs match docs/{zh,en}/<slug>.md.
//
// "available: false" means the chapter exists in the curriculum but its
// docs aren't written yet — the link will render but go to a placeholder.

export type ChapterMeta = {
  slug: string;
  num: string; // "s01", "s02", "s_full"
  title: { zh: string; en: string };
  available: boolean;
};

export const CURRICULUM: ChapterMeta[] = [
  {
    slug: "multi-model",
    num: "M",
    title: {
      zh: "多模型接入指南（DeepSeek / Qwen / 自托管 …）",
      en: "Multi-model guide (DeepSeek / Qwen / self-hosted …)",
    },
    available: true,
  },
  {
    slug: "s01-minimum-agent-loop",
    num: "s01",
    title: { zh: "最小 Agent 回合循环", en: "Minimum agent reply loop" },
    available: true,
  },
  {
    slug: "s02-message-content-types",
    num: "s02",
    title: { zh: "消息与内容类型", en: "Message & content types" },
    available: true,
  },
  {
    slug: "s03-provider-abstraction",
    num: "s03",
    title: {
      zh: "Provider 抽象与流式",
      en: "Provider abstraction + streaming",
    },
    available: true,
  },
  {
    slug: "s04-system-prompt-templating",
    num: "s04",
    title: { zh: "系统提示词模板渲染", en: "System prompt templating" },
    available: true,
  },
  {
    slug: "s05-mcp-extension-client",
    num: "s05",
    title: { zh: "MCP 扩展客户端", en: "MCP extension client" },
    available: true,
  },
  {
    slug: "s06-tool-dispatch-router",
    num: "s06",
    title: { zh: "工具分发路由", en: "Tool dispatch router" },
    available: true,
  },
  {
    slug: "s07-tool-approval-permissions",
    num: "s07",
    title: { zh: "工具审批与权限", en: "Tool approval & permissions" },
    available: true,
  },
  {
    slug: "s08-session-persistence",
    num: "s08",
    title: { zh: "会话持久化", en: "Session persistence" },
    available: true,
  },
  {
    slug: "s09-context-compaction",
    num: "s09",
    title: { zh: "上下文压缩", en: "Context compaction" },
    available: true,
  },
  {
    slug: "s10-recipe-system",
    num: "s10",
    title: { zh: "Recipe 配方系统", en: "Recipe system" },
    available: true,
  },
  {
    slug: "s_full-integration",
    num: "s_full",
    title: { zh: "集成完整 Agent", en: "Integrated full agent" },
    available: true,
  },
  {
    slug: "appendix-a-extensions-as-mcp-servers",
    num: "A",
    title: {
      zh: "附录 A · 扩展即 MCP 服务器",
      en: "Appendix A · Extensions as MCP servers",
    },
    available: true,
  },
  {
    slug: "appendix-b-upstream-map",
    num: "B",
    title: {
      zh: "附录 B · 上游源码导读地图",
      en: "Appendix B · Upstream source-reading map",
    },
    available: true,
  },
];

export type Locale = "zh" | "en";

export function chapterTitle(c: ChapterMeta, locale: Locale): string {
  return c.title[locale];
}
