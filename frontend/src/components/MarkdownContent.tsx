import { isValidElement, memo, useMemo, useState, type ReactNode } from 'react';
import Markdown, { type Components } from 'react-markdown';
import remarkGfm from 'remark-gfm';

interface MarkdownContentProps {
  content: string;
  /** 流式输出阶段自动容错未闭合代码块与强调符号，减少闪烁 */
  streaming?: boolean;
  /** 紧凑模式（用于群聊 Agent 摘要卡片、思考过程等局部容器） */
  compact?: boolean;
  className?: string;
}

/**
 * 在流式逐字输出阶段对常见未闭合 Markdown 语法做轻量补齐：
 * 1. 未闭合的围栏代码块（奇数个 ```）临时补闭合，避免整块代码退回纯文本再跳变；
 * 2. 代码块外部未闭合的成对 ** 做末尾临时补齐，减少裸星号闪现。
 */
function normalizeStreamingMarkdown(raw: string): string {
  if (!raw) return '';
  let text = raw;

  // 统计行首围栏代码块标记次数
  const fenceMatches = text.match(/^[ \t]*```/gm);
  const inOpenFence = Boolean(fenceMatches && fenceMatches.length % 2 === 1);
  if (inOpenFence) {
    text = `${text}\n\`\`\``;
    return text;
  }

  // 若末尾处于普通文本段落，检查最后一行是否存在单个未闭合的 **
  const lastNewline = text.lastIndexOf('\n');
  const tailLine = text.slice(lastNewline + 1);
  const boldMarkers = tailLine.match(/\*\*/g);
  if (boldMarkers && boldMarkers.length % 2 === 1 && !tailLine.endsWith('*')) {
    text = `${text}**`;
  }

  return text;
}

function extractText(node: ReactNode): string {
  if (typeof node === 'string' || typeof node === 'number') {
    return String(node);
  }
  if (Array.isArray(node)) {
    return node.map(extractText).join('');
  }
  if (isValidElement<{ children?: ReactNode }>(node)) {
    return extractText(node.props.children);
  }
  return '';
}

function CodeBlockPre({ children }: { children?: ReactNode }) {
  const [copied, setCopied] = useState(false);

  const { language, rawCode } = useMemo(() => {
    let lang = '';
    if (isValidElement<{ className?: string; children?: ReactNode }>(children)) {
      const cls = children.props.className ?? '';
      const matched = /language-([\w#+.-]+)/i.exec(cls);
      if (matched) lang = matched[1];
    }
    const text = extractText(children).replace(/\n$/, '');
    return { language: lang, rawCode: text };
  }, [children]);

  const handleCopy = async () => {
    if (!rawCode) return;
    try {
      await navigator.clipboard.writeText(rawCode);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1800);
    } catch {
      // 忽略受限剪贴板环境报错
    }
  };

  return (
    <div className="my-2.5 overflow-hidden rounded-lg border border-white/10 bg-[#090d12]">
      <div className="flex items-center justify-between border-b border-white/8 bg-[#11161d]/90 px-3 py-1.5">
        <span className="font-mono text-[11px] text-[#8b9bb0]">
          {language || 'text'}
        </span>
        <button
          type="button"
          onClick={() => void handleCopy()}
          className="rounded px-2 py-0.5 text-[11px] font-medium text-[#a7b4c6] transition hover:bg-white/10 hover:text-white"
        >
          {copied ? '已复制' : '复制'}
        </button>
      </div>
      <pre className="overflow-x-auto p-3 font-mono text-[12px] leading-relaxed text-[#dbe6f5]">
        {children}
      </pre>
    </div>
  );
}

const REMARK_PLUGINS = [remarkGfm];

function buildComponents(compact: boolean): Components {
  const bodySize = compact ? 'text-[13px] leading-[1.65]' : 'text-[13.5px] leading-[1.7]';

  return {
    h1: ({ children }) => (
      <h1 className="mt-4 mb-2 text-base font-bold text-white first:mt-0">{children}</h1>
    ),
    h2: ({ children }) => (
      <h2 className="mt-4 mb-2 border-b border-white/8 pb-1 text-[14.5px] font-bold text-[#f3f6fa] first:mt-0">
        {children}
      </h2>
    ),
    h3: ({ children }) => (
      <h3 className="mt-3 mb-1.5 text-[13.5px] font-semibold text-[#eef2f6] first:mt-0">
        {children}
      </h3>
    ),
    h4: ({ children }) => (
      <h4 className="mt-2.5 mb-1 text-[13px] font-semibold text-[#dce3ec] first:mt-0">
        {children}
      </h4>
    ),
    p: ({ children }) => (
      <p className={`my-2 break-words text-[#e6edf5] first:mt-0 last:mb-0 ${bodySize}`}>
        {children}
      </p>
    ),
    strong: ({ children }) => <strong className="font-semibold text-white">{children}</strong>,
    em: ({ children }) => <em className="italic text-[#dce3ec]">{children}</em>,
    del: ({ children }) => <del className="text-[#8b9bb0] line-through">{children}</del>,
    ul: ({ children }) => (
      <ul className={`my-2 list-disc space-y-1 pl-5 text-[#e6edf5] first:mt-0 last:mb-0 ${bodySize}`}>
        {children}
      </ul>
    ),
    ol: ({ children }) => (
      <ol className={`my-2 list-decimal space-y-1 pl-5 text-[#e6edf5] first:mt-0 last:mb-0 ${bodySize}`}>
        {children}
      </ol>
    ),
    li: ({ children }) => <li className="break-words pl-0.5">{children}</li>,
    blockquote: ({ children }) => (
      <blockquote className="my-2.5 rounded-r-md border-l-2 border-emerald-400/55 bg-white/[0.03] px-3.5 py-2 text-[#c9d4e3]">
        {children}
      </blockquote>
    ),
    hr: () => <hr className="my-3.5 border-white/10" />,
    a: ({ href, children }) => {
      if (!href) {
        return <span className="text-[#c9d4e3]">{children}</span>;
      }
      return (
        <a
          href={href}
          target="_blank"
          rel="noopener noreferrer"
          className="text-sky-300 underline decoration-sky-400/40 underline-offset-2 transition hover:text-sky-200"
        >
          {children}
        </a>
      );
    },
    img: ({ alt, src }) => {
      const label = alt?.trim() || '未命名图片';
      const safeHint = src ? src.replace(/\s+/g, '') : '';
      return (
        <span
          data-testid="markdown-blocked-image"
          title={safeHint ? `已拦截外链图片请求：${safeHint}` : '已拦截外链图片请求'}
          className="my-1 inline-flex max-w-full items-center gap-1.5 rounded-md border border-white/10 bg-white/[0.04] px-2.5 py-1 text-xs text-[#9aa7b8]"
        >
          <svg
            viewBox="0 0 16 16"
            fill="none"
            aria-hidden="true"
            className="h-3.5 w-3.5 shrink-0 text-amber-300/80"
          >
            <rect x="2" y="3" width="12" height="10" rx="1.5" stroke="currentColor" strokeWidth="1.35" />
            <path
              d="M2.5 11.2 6 7.8l2.6 2.5 1.8-1.7 3.1 2.6"
              stroke="currentColor"
              strokeWidth="1.35"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
            <path d="M3 13 13 3" stroke="currentColor" strokeWidth="1.35" strokeLinecap="round" />
          </svg>
          <span className="truncate font-medium text-[#d4dde8]">{label}</span>
          <span className="shrink-0 text-[11px] text-[#8b9bb0]">（已拦截外链图片）</span>
        </span>
      );
    },
    pre: ({ children }) => <CodeBlockPre>{children}</CodeBlockPre>,
    code: ({ className, children, ...rest }) => (
      <code
        {...rest}
        className={`rounded bg-white/[0.08] px-1.5 py-0.5 font-mono text-[12px] text-emerald-200 [pre_&]:rounded-none [pre_&]:bg-transparent [pre_&]:p-0 [pre_&]:text-[12px] [pre_&]:text-[#dbe6f5] ${
          className ?? ''
        }`}
      >
        {children}
      </code>
    ),
    table: ({ children }) => (
      <div className="my-2.5 w-full overflow-x-auto rounded-lg border border-white/10 bg-[#0b0f15]">
        <table className="w-full min-w-[420px] border-collapse text-left text-xs text-[#dce3ec]">
          {children}
        </table>
      </div>
    ),
    thead: ({ children }) => (
      <thead className="bg-[#121821] text-[11.5px] font-semibold text-[#eef2f6]">
        {children}
      </thead>
    ),
    tbody: ({ children }) => <tbody className="divide-y divide-white/8">{children}</tbody>,
    tr: ({ children }) => <tr className="transition hover:bg-white/[0.02]">{children}</tr>,
    th: ({ children }) => (
      <th className="border-b border-white/10 px-3 py-2 font-semibold whitespace-nowrap">
        {children}
      </th>
    ),
    td: ({ children }) => (
      <td className="px-3 py-2 align-top leading-relaxed text-[#d4dde8]">{children}</td>
    ),
  };
}

const FULL_COMPONENTS = buildComponents(false);
const COMPACT_COMPONENTS = buildComponents(true);

export const MarkdownContent = memo(function MarkdownContent({
  content,
  streaming = false,
  compact = false,
  className = '',
}: MarkdownContentProps) {
  const prepared = useMemo(
    () => (streaming ? normalizeStreamingMarkdown(content) : content),
    [content, streaming],
  );

  return (
    <div
      data-testid="markdown-content"
      className={`min-w-0 break-words ${compact ? '' : 'max-w-[78ch]'} ${className}`}
    >
      <Markdown
        remarkPlugins={REMARK_PLUGINS}
        components={compact ? COMPACT_COMPONENTS : FULL_COMPONENTS}
      >
        {prepared}
      </Markdown>
    </div>
  );
});
