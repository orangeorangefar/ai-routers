// 职责: 把运营方写的 Markdown（法律文档、公告）渲染成 React 元素，原始 HTML 一律丢弃。
// 关联文件:
//   frontend/src/features/commercial/legal/index.tsx
//   frontend/src/features/commercial/portal/announcement-bar.tsx
// 注意事项:
//   不要加 rehype-raw：skipHtml 让 Markdown 里的 HTML 标签直接丢掉；链接经 react-markdown 默认的 urlTransform 过滤 javascript: 等协议。
//   本项目没有 GFM 插件，表格、删除线按普通文本显示。
import type { ComponentProps } from 'react';
import Markdown from 'react-markdown';
import { cn } from '@/lib/utils';

const INLINE_ELEMENTS = ['p', 'a', 'strong', 'em', 'code', 'br'];

const BLOCK_STYLES =
  'text-sm leading-7 [&_a]:font-medium [&_a]:underline [&_a]:underline-offset-4 [&_blockquote]:border-l-2 [&_blockquote]:pl-4 [&_blockquote]:text-muted-foreground [&_code]:rounded [&_code]:bg-muted [&_code]:px-1 [&_code]:font-mono [&_code]:text-[0.85em] [&_h1]:mt-8 [&_h1]:text-2xl [&_h1]:font-semibold [&_h2]:mt-8 [&_h2]:text-xl [&_h2]:font-semibold [&_h3]:mt-6 [&_h3]:text-base [&_h3]:font-semibold [&_hr]:my-8 [&_li]:mt-1 [&_ol]:mt-3 [&_ol]:list-decimal [&_ol]:pl-6 [&_p]:mt-3 [&_pre]:mt-3 [&_pre]:overflow-x-auto [&_pre]:rounded-md [&_pre]:bg-muted [&_pre]:p-3 [&_ul]:mt-3 [&_ul]:list-disc [&_ul]:pl-6 [&>*:first-child]:mt-0';

const INLINE_STYLES = '[&_a]:font-medium [&_a]:underline [&_a]:underline-offset-4 [&_code]:font-mono [&_p]:inline';

function ExternalLink({ node: _node, ...props }: ComponentProps<'a'> & { node?: unknown }) {
  return <a {...props} target='_blank' rel='noopener noreferrer' />;
}

export function SafeMarkdown({ text, inline, className }: { text: string; inline?: boolean; className?: string }) {
  return (
    <div className={cn(inline ? INLINE_STYLES : BLOCK_STYLES, className)}>
      <Markdown skipHtml allowedElements={inline ? INLINE_ELEMENTS : undefined} unwrapDisallowed components={{ a: ExternalLink }}>
        {text}
      </Markdown>
    </div>
  );
}
