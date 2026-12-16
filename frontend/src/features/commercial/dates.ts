// 职责: 按界面语言格式化商业化页面上的日期与时间，空值或无法解析的值显示为 —。
// 关联文件:
//   frontend/src/features/commercial/billing/index.tsx
//   frontend/src/features/commercial/account/index.tsx
//   frontend/src/features/commercial/legal/index.tsx

const localeOf = (language: string | undefined) => (language?.toLowerCase().startsWith('zh') ? 'zh-CN' : 'en-US');

function parse(value: string | null | undefined): Date | null {
  if (!value) return null;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? null : date;
}

export function formatDateTime(value: string | null | undefined, language: string | undefined): string {
  const date = parse(value);
  return date ? date.toLocaleString(localeOf(language), { dateStyle: 'medium', timeStyle: 'short' }) : '—';
}

export function formatDate(value: string | null | undefined, language: string | undefined): string {
  const date = parse(value);
  return date ? date.toLocaleDateString(localeOf(language), { dateStyle: 'medium' }) : '—';
}
