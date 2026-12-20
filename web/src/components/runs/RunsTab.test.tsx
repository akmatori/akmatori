import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import RunsTab from './RunsTab';
import type { AgentRun } from '../../types';

const run = (over: Partial<AgentRun>): AgentRun => ({
  run_id: 'run-00001',
  scope_uuid: 's1',
  source_kind: 'cron',
  provider: 'openai',
  model: 'big-model',
  status: 'completed',
  tokens_used: 0,
  execution_time_ms: 0,
  cost_usd: 0,
  started_at: '2026-01-01T00:00:00Z',
  ...over,
});

describe('RunsTab fallback badge', () => {
  it('shows the stored reason and does not claim that the primary failed', () => {
    const reason = 'cron job LLM config "cheap" is disabled; using the active config instead';
    render(<RunsTab runs={[run({ fallback_from: 'anthropic/small-model', fallback_reason: reason })]} />);
    const badge = screen.getByText('Fallback LLM (instead of anthropic/small-model)');
    expect(badge.getAttribute('title')).toBe(reason);
  });

  it('shows no badge for a run on the intended config', () => {
    render(<RunsTab runs={[run({})]} />);
    expect(screen.queryByText(/Fallback LLM/)).toBeNull();
  });
});
