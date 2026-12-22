// 职责: 官网和控制台顶部的站内公告条：读取公开接口里正在生效的公告，按语言显示，可逐条关闭并记在 localStorage。
// 关联文件:
//   frontend/src/features/commercial/site.ts
//   frontend/src/features/commercial/safe-markdown.tsx
//   frontend/src/features/commercial/portal/index.tsx
//   frontend/src/authenticated-layout.tsx
//   frontend/src/locales/en/commercial.json
//   frontend/src/locales/zh-CN/commercial.json
// 注意事项:
//   关闭记录按 id + updated_at 记：运营方修改公告后会重新显示；只保留仍在列表里的记录，不会无限增长。
//   公告正文是纯文本或 Markdown，只能经 SafeMarkdown 渲染，不能当 HTML。
import { useState } from 'react';
import { Pin, X } from 'lucide-react';
import { useTranslation } from 'react-i18next';
import { cn } from '@/lib/utils';
import type { Announcement } from '../api';
import { SafeMarkdown } from '../safe-markdown';
import { useSiteInfo } from '../site';

const STORAGE_KEY = 'airouters_dismissed_announcements';

const LEVEL_STYLES: Record<Announcement['level'], string> = {
  info: 'bg-secondary text-foreground',
  warning: 'bg-amber-500/15 text-amber-950 dark:text-amber-100',
  critical: 'bg-destructive/15 text-destructive dark:text-red-200',
};

function stamp(a: Announcement) {
  return `${a.id}:${a.updated_at}`;
}

function readDismissed(): string[] {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? '[]');
    return Array.isArray(value) ? value.filter((v): v is string => typeof v === 'string') : [];
  } catch {
    return [];
  }
}

export function AnnouncementBar() {
  const { t, i18n } = useTranslation();
  const site = useSiteInfo();
  const [dismissed, setDismissed] = useState(readDismissed);
  const all = site.data?.announcements ?? [];
  const visible = all.filter((a) => !dismissed.includes(stamp(a)));
  if (visible.length === 0) return null;
  const isZh = i18n.language.toLowerCase().startsWith('zh');

  const dismiss = (a: Announcement) => {
    const live = new Set(all.map(stamp));
    const next = [...dismissed.filter((k) => live.has(k)), stamp(a)];
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
    } catch {
      // Storage may be full or blocked: the notice stays hidden for this visit only.
    }
    setDismissed(next);
  };

  return (
    <div className='border-border divide-border shrink-0 divide-y border-b' data-testid='announcements'>
      {visible.map((a) => {
        const title = isZh ? a.title_zh || a.title_en : a.title_en || a.title_zh;
        const body = isZh ? a.body_zh || a.body_en : a.body_en || a.body_zh;
        return (
          <div key={a.id} role={a.level === 'info' ? 'status' : 'alert'} className={cn('text-sm', LEVEL_STYLES[a.level] ?? LEVEL_STYLES.info)}>
            <div className='mx-auto flex max-w-[1360px] items-start gap-3 px-4 py-2.5 sm:px-6'>
              <div className='min-w-0 flex-1 break-words'>
                {a.pinned && (
                  <span className='bg-foreground/10 mr-2 inline-flex items-center gap-1 rounded px-1.5 py-0.5 align-middle text-[11px] font-medium'>
                    <Pin className='size-3' aria-hidden='true' />
                    {t('commercial.portal.pinned')}
                  </span>
                )}
                {title && <span className='mr-2 font-semibold'>{title}</span>}
                {body && <SafeMarkdown inline text={body} className='inline' />}
              </div>
              <button
                type='button'
                onClick={() => dismiss(a)}
                aria-label={t('commercial.portal.dismissAnnouncement')}
                className='-mr-1 shrink-0 rounded p-1 opacity-70 transition-opacity hover:opacity-100'
              >
                <X className='size-4' />
              </button>
            </div>
          </div>
        );
      })}
    </div>
  );
}
