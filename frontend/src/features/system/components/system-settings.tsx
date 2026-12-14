'use client';

import type { ComponentProps } from 'react';
import { SystemSettingsTabs } from './tabs';

// This component is kept for backward compatibility but is no longer used
// The tabbed interface is now implemented in SystemSettingsTabs
export function SystemSettings(props: ComponentProps<typeof SystemSettingsTabs>) {
  return <SystemSettingsTabs {...props} />;
}
