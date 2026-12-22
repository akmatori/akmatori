import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import type { Proposal } from '../types';

const proposalsApi = vi.hoisted(() => ({ list: vi.fn(), get: vi.fn(), approve: vi.fn(), reject: vi.fn() }));

vi.mock('../api/client', () => ({ proposalsApi }));
vi.mock('../components/proposals/ProposalChatPanel', () => ({ default: () => null }));

import Proposals from './Proposals';
import ProposalDetail from './ProposalDetail';

const proposal = (over: Partial<Proposal>): Proposal => ({
  id: 1,
  uuid: 'p1',
  kind: 'runbook_update',
  status: 'approved',
  title: 'Refresh the DNS runbook',
  reasoning: '',
  target_ref: '7',
  current_snapshot: '{"title":"DNS","content":"old steps"}',
  proposed_content: '{"title":"DNS","content":"new steps"}',
  evaluation_run_uuid: '',
  chat_incident_uuid: '',
  created_by: 'evaluator',
  approved_by: 'auto',
  apply_error: '',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  ...over,
});

beforeEach(() => {
  vi.clearAllMocks();
});

describe('auto-approved badge', () => {
  it('marks only automatic decisions in the list', async () => {
    proposalsApi.list.mockResolvedValue({
      data: [
        proposal({}),
        proposal({ uuid: 'p2', title: 'By hand', approved_by: 'operator' }),
        proposal({ uuid: 'p3', title: 'Before the upgrade', approved_by: '' }),
        proposal({ uuid: 'p4', title: 'Broken', status: 'apply_failed' }),
      ],
      pagination: { total: 4 },
    });
    render(<MemoryRouter><Proposals /></MemoryRouter>);

    const row = (title: string) => screen.getByText(title).closest('tr')?.textContent;
    await screen.findByText('By hand');
    expect(row('Refresh the DNS runbook')).toContain('Auto-approved');
    expect(row('By hand')).not.toContain('Auto-approve');
    expect(row('Before the upgrade')).not.toContain('Auto-approve');
    expect(row('Broken')).toContain('Auto-approve tried');
  });

  it('shows the badge and the diff on the detail page', async () => {
    proposalsApi.get.mockResolvedValue(proposal({}));
    render(
      <MemoryRouter initialEntries={['/proposals/p1']}>
        <Routes><Route path="/proposals/:uuid" element={<ProposalDetail />} /></Routes>
      </MemoryRouter>,
    );
    expect(await screen.findByText('Auto-approved')).toBeTruthy();
    expect(screen.getByText('old steps')).toBeTruthy();
    expect(screen.getByText('new steps')).toBeTruthy();
  });
});

describe('decision', () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    { action: 'approve' as const, button: 'Approve & apply' },
    { action: 'reject' as const, button: 'Reject' },
  ])('$action sends the version on screen and shows a failure that came first', async ({ action, button }) => {
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    proposalsApi.get
      .mockResolvedValueOnce(proposal({ status: 'pending', approved_by: '' }))
      .mockResolvedValue(
        proposal({ status: 'apply_failed', apply_error: 'disk full', updated_at: '2026-01-01T00:05:00Z' }),
      );
    proposalsApi[action].mockRejectedValue(new Error('it changed since it was reviewed'));
    render(
      <MemoryRouter initialEntries={['/proposals/p1']}>
        <Routes><Route path="/proposals/:uuid" element={<ProposalDetail />} /></Routes>
      </MemoryRouter>,
    );

    fireEvent.click(await screen.findByRole('button', { name: button }));
    expect(await screen.findByRole('button', { name: 'Retry apply' })).toBeTruthy();
    expect(screen.getByText('it changed since it was reviewed')).toBeTruthy();
    expect(screen.getByText('Apply failed: disk full')).toBeTruthy();
    expect(proposalsApi[action]).toHaveBeenCalledWith('p1', '2026-01-01T00:00:00Z');

    fireEvent.click(screen.getByRole('button', { name: action === 'approve' ? 'Retry apply' : 'Reject' }));
    expect(proposalsApi[action]).toHaveBeenLastCalledWith('p1', '2026-01-01T00:05:00Z');
    await screen.findByRole('button', { name: 'Retry apply' });
  });
});

describe('running apply', () => {
  afterEach(() => {
    vi.useRealTimers();
  });

  const renderDetail = async () => {
    render(
      <MemoryRouter initialEntries={['/proposals/p1']}>
        <Routes><Route path="/proposals/:uuid" element={<ProposalDetail />} /></Routes>
      </MemoryRouter>,
    );
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
  };

  it.each([
    { name: 'success', result: proposal({}), label: 'Applied', retry: false },
    {
      name: 'failure',
      result: proposal({ status: 'apply_failed', apply_error: 'disk full' }),
      label: 'Apply failed',
      retry: true,
    },
  ])('offers no action until the apply ends, then shows the $name', async ({ result, label, retry }) => {
    vi.useFakeTimers();
    proposalsApi.get.mockResolvedValueOnce(proposal({ status: 'applying' })).mockResolvedValue(result);
    await renderDetail();
    expect(screen.getByText('Applying')).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();
    expect(screen.queryByText(/Apply failed/)).toBeNull();

    await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
    expect(screen.getByText(label)).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Retry apply' }) !== null).toBe(retry);

    await act(async () => { await vi.advanceTimersByTimeAsync(10000); });
    expect(proposalsApi.get).toHaveBeenCalledTimes(2);
  });

  it('follows a pending proposal to its automatic approval, also after a failed refresh', async () => {
    vi.useFakeTimers();
    proposalsApi.get
      .mockResolvedValueOnce(proposal({ status: 'pending', approved_by: '' }))
      .mockRejectedValueOnce(new Error('network down'))
      .mockResolvedValue(proposal({}));
    await renderDetail();
    expect(screen.getByRole('button', { name: 'Approve & apply' })).toBeTruthy();

    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(proposalsApi.get).toHaveBeenCalledTimes(2);
    expect(screen.queryByText('network down')).toBeNull();
    expect(screen.getByRole('button', { name: 'Approve & apply' })).toBeTruthy();

    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(screen.getByText('Auto-approved')).toBeTruthy();
    expect(screen.queryByRole('button')).toBeNull();

    await act(async () => { await vi.advanceTimersByTimeAsync(20000); });
    expect(proposalsApi.get).toHaveBeenCalledTimes(3);
  });

  it.each([
    { name: 'a kind that always needs an operator', over: { kind: 'cron_new' as const } },
    { name: 'an operator proposal', over: { created_by: 'operator' } },
  ])('does not poll for $name', async ({ over }) => {
    vi.useFakeTimers();
    proposalsApi.get.mockResolvedValue(proposal({ status: 'pending', approved_by: '', ...over }));
    await renderDetail();
    await act(async () => { await vi.advanceTimersByTimeAsync(20000); });
    expect(proposalsApi.get).toHaveBeenCalledTimes(1);
  });
});
