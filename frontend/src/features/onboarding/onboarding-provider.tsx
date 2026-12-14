'use client';

import React, { useState } from 'react';
import { useOnboardingInfo } from '@/features/system/data/system';
import { useAuthStore } from '@/stores/authStore';
import { AutoDisableChannelOnboardingFlow } from './auto-disable-channel-onboarding-flow';
import { OnboardingFlow } from './onboarding-flow';

type OnboardingMode = 'none' | 'main' | 'autoDisableChannel';

interface OnboardingProviderProps {
  children: React.ReactNode;
  showOnboarding?: boolean;
  onComplete?: () => void;
}

// Returns null while the info is still loading for an owner: keep whatever is showing.
function resolveOnboardingMode(
  onboardingInfo: ReturnType<typeof useOnboardingInfo>['data'],
  isLoading: boolean,
  showOnboarding: boolean,
  isOwner: boolean
): OnboardingMode | null {
  if (!showOnboarding || !isOwner) return 'none';
  if (isLoading) return null;
  if (!onboardingInfo || !onboardingInfo.onboarded) return 'main';
  if (!onboardingInfo.autoDisableChannel?.onboarded) return 'autoDisableChannel';
  return 'none';
}

export function OnboardingProvider({ children, showOnboarding = true, onComplete }: OnboardingProviderProps) {
  const { data: onboardingInfo, isLoading } = useOnboardingInfo();
  const user = useAuthStore((state) => state.auth.user);
  const isOwner = user?.isOwner ?? false;
  const [mode, setMode] = useState<OnboardingMode>(
    () => resolveOnboardingMode(onboardingInfo, isLoading, showOnboarding, isOwner) ?? 'none'
  );

  // Recompute when the inputs change; completing a flow sets 'none' until they do.
  const [syncedFrom, setSyncedFrom] = useState({ onboardingInfo, isLoading, showOnboarding, isOwner });
  if (
    syncedFrom.onboardingInfo !== onboardingInfo ||
    syncedFrom.isLoading !== isLoading ||
    syncedFrom.showOnboarding !== showOnboarding ||
    syncedFrom.isOwner !== isOwner
  ) {
    setSyncedFrom({ onboardingInfo, isLoading, showOnboarding, isOwner });
    const next = resolveOnboardingMode(onboardingInfo, isLoading, showOnboarding, isOwner);
    if (next) setMode(next);
  }

  const handleComplete = () => {
    setMode('none');
    onComplete?.();
  };

  return (
    <>
      {children}
      {mode === 'main' && <OnboardingFlow onComplete={handleComplete} />}
      {mode === 'autoDisableChannel' && <AutoDisableChannelOnboardingFlow onComplete={handleComplete} />}
    </>
  );
}
