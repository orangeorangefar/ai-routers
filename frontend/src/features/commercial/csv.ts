// 职责: 提供防 CSV 公式注入 (CWE-1236) 的单元格转义与 UTF-8 BOM CSV 文件导出工具。
// 关联文件:
//   frontend/src/features/commercial/billing/ledger-card.tsx
//   frontend/src/features/commercial/admin/index.tsx
//   frontend/src/features/commercial/csv.test.mjs
// 注意事项:
//   以 =、+、-、@ 或前导制表符/回车加这些字符开头的文本会自动前置单引号 (')，防止 Excel/WPS 触发公式执行。
//   数字和纯数字文本（如 -0.001234）原样写出：加了引号的负数金额在表格里是文本，求和时会被跳过。
//   csv.test.mjs 用 Node 直接加载本文件，不能有 import。

const FORMULA_PREFIX_PATTERN = /^[\t\r\n ]*[=+\-@]/;
const PLAIN_NUMBER_PATTERN = /^-?\d+(\.\d+)?$/;

export function sanitizeCsvCell(value: string | number | null | undefined): string {
  const raw = String(value ?? '');
  const formula = typeof value !== 'number' && !PLAIN_NUMBER_PATTERN.test(raw) && FORMULA_PREFIX_PATTERN.test(raw);
  const neutralized = formula ? `'${raw}` : raw;
  return /[",\n\r]/.test(neutralized) ? `"${neutralized.replace(/"/g, '""')}"` : neutralized;
}

export function buildSafeCsv(headers: string[], rows: (string | number | null | undefined)[][]): string {
  return '\uFEFF' + [headers.map(sanitizeCsvCell).join(','), ...rows.map((r) => r.map(sanitizeCsvCell).join(','))].join('\n');
}

export function downloadSafeCsv(filename: string, headers: string[], rows: (string | number | null | undefined)[][]): void {
  const csv = buildSafeCsv(headers, rows);
  const blob = new Blob([csv], { type: 'text/csv;charset=utf-8;' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}
