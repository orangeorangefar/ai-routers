// 职责: 列出 index.css 定义的全部配色方案，供主题上下文和外观设置共用。
// 关联文件:
//   frontend/src/context/theme-context.tsx
//   frontend/src/features/settings/appearance/appearance-form.tsx
//   frontend/src/components/theme-switch.tsx
//   frontend/src/index.css
// 注意事项:
//   新增配色时同时加 index.css 的 .<name> / .dark.<name>、theme.colors.<name> 文案，以及 theme-switch.tsx 里带色块的菜单项。

export const COLOR_SCHEMES = ['vercel', 'blue', 'green', 'purple', 'orange', 'red', 'black', 'cream', 'claude', 'starry'] as const;

export type ColorScheme = (typeof COLOR_SCHEMES)[number];
