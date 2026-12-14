/**
 * Available font families, grouped by category.
 * - `system`: use the OS default font (ui-sans-serif / ui-serif / ui-monospace), independent of theme.
 * - `theme`: follow the active theme's default font (no override).
 *
 * Only fonts that need no download are offered: Geist and Geist Mono are self-hosted (the
 * `@font-face` rules at the top of index.css, files under src/assets/fonts), Georgia ships with
 * the OS. No font comes from a third-party CDN, so the deploy CSP allows none.
 *
 * To add a font: put its woff2 under src/assets/fonts with its license, declare it in index.css,
 * then add it to the matching list and to `fontStacks` / `fontLabels` below.
 */

/** Sans-serif options for the main UI font (--font-sans). */
export const sansFonts = ['geist', 'system', 'theme'] as const;

/** Serif options (--font-serif). */
export const serifFonts = ['georgia', 'system', 'theme'] as const;

/** Monospace options (--font-mono). */
export const monoFonts = ['geist-mono', 'system', 'theme'] as const;

// Chinese glyphs are not in Geist; these system fonts cover macOS, older macOS and Windows.
const CJK_FALLBACK = "'PingFang SC', 'Hiragino Sans GB', 'Microsoft YaHei'";

/** Font-family stack for each named font ('system' / 'theme' are handled separately). */
export const fontStacks: Record<string, string> = {
  geist: `'Geist', ${CJK_FALLBACK}, ui-sans-serif, system-ui, -apple-system, 'Segoe UI', Roboto, sans-serif`,
  georgia: "Georgia, Cambria, 'Times New Roman', Times, serif",
  'geist-mono': `'Geist Mono', ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, ${CJK_FALLBACK}, monospace`,
};

/** OS default font stacks — the 'system' option maps to these (not affected by theme). */
export const systemStacks: Record<'sans' | 'serif' | 'mono', string> = {
  sans: "ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, 'Noto Sans', sans-serif",
  serif: "ui-serif, Georgia, Cambria, 'Times New Roman', Times, serif",
  mono: "ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, 'Liberation Mono', 'Courier New', monospace",
};

/** Human-readable label for each option ('system' / 'theme' are translated in the theme menu). */
export const fontLabels: Record<string, string> = {
  geist: 'Geist',
  'geist-mono': 'Geist Mono',
  georgia: 'Georgia',
};
