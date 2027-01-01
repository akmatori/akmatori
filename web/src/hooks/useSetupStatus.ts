import { useState, useEffect, useCallback } from 'react';
import { llmSettingsApi } from '../api/client';
import type { LLMConfig } from '../types';

const ONBOARDING_DISMISSED_KEY = 'akmatori_onboarding_dismissed';

interface SetupStatus {
  isLoading: boolean;
  isConfigured: boolean;
  /** The configuration that investigations use. Undefined while it is not known. */
  activeConfig?: LLMConfig;
  showOnboarding: boolean;
  dismissOnboarding: () => void;
  markComplete: () => void;
  recheckStatus: () => Promise<void>;
}

export function useSetupStatus(): SetupStatus {
  const [isLoading, setIsLoading] = useState(true);
  const [isConfigured, setIsConfigured] = useState(false);
  const [activeConfig, setActiveConfig] = useState<LLMConfig>();
  const [dismissed, setDismissed] = useState(() => {
    return localStorage.getItem(ONBOARDING_DISMISSED_KEY) === 'true';
  });

  const checkStatus = useCallback(async () => {
    try {
      setIsLoading(true);
      const response = await llmSettingsApi.list();
      const active = response.configs.find(c => c.id === response.active_id);
      setActiveConfig(active);
      setIsConfigured(active?.is_configured ?? false);
    } catch {
      // If we can't check, assume not configured
      setIsConfigured(false);
    } finally {
      setIsLoading(false);
    }
  }, []);

  useEffect(() => {
    checkStatus();
  }, [checkStatus]);

  const dismissOnboarding = useCallback(() => {
    setDismissed(true);
    localStorage.setItem(ONBOARDING_DISMISSED_KEY, 'true');
  }, []);

  const markComplete = useCallback(() => {
    setIsConfigured(true);
    setDismissed(true);
    localStorage.setItem(ONBOARDING_DISMISSED_KEY, 'true');
  }, []);

  return {
    isLoading,
    isConfigured,
    activeConfig,
    showOnboarding: !isLoading && !isConfigured && !dismissed,
    dismissOnboarding,
    markComplete,
    recheckStatus: checkStatus,
  };
}
