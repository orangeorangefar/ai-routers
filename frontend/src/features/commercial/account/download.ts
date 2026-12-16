// 职责: 把文本内容保存成本地文件（恢复码 txt、账户数据 JSON），不经过服务器跳转。
// 关联文件:
//   frontend/src/features/commercial/account/mfa-section.tsx
//   frontend/src/features/commercial/account/index.tsx

export function downloadText(filename: string, content: string, type = 'text/plain;charset=utf-8'): void {
  const url = URL.createObjectURL(new Blob([content], { type }));
  const a = document.createElement('a');
  a.href = url;
  a.download = filename;
  a.click();
  URL.revokeObjectURL(url);
}
