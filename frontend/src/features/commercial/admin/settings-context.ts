// 职责: 设置页表单的共享状态：当前表单值、出错字段、服务器锁定字段，以及字段 id 规则。
// 关联文件:
//   frontend/src/features/commercial/admin/settings-tab.tsx
//   frontend/src/features/commercial/admin/settings-fields.tsx
//   frontend/src/features/commercial/admin/utils.ts
import { createContext, useContext } from 'react';
import type { SettingsForm } from './utils';

export interface SettingsState {
  form: SettingsForm;
  set: (key: string, value: string | boolean) => void;
  /** The setting the last save failed on, and the server's words about it. */
  error: { key: string | null; text?: string } | null;
  /** Settings the server config pins (locked_by_server), shown read-only. */
  locked: ReadonlySet<string>;
}

export const SettingsContext = createContext<SettingsState | null>(null);

export function useSettingsState(): SettingsState {
  const state = useContext(SettingsContext);
  if (!state) throw new Error('settings fields must render inside SettingsContext');
  return state;
}

/** The DOM id of a setting's input, for labels and for focusing the field a 400 names. */
export function settingId(key: string): string {
  return `setting-${key.replace('.', '-')}`;
}
