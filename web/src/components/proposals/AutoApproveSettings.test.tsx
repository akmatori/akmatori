import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';

const generalSettingsApi = vi.hoisted(() => ({ get: vi.fn(), update: vi.fn() }));

vi.mock('../../api/client', () => ({ generalSettingsApi }));

import AutoApproveSettings from './AutoApproveSettings';

const box = (name: string) => screen.getByRole('checkbox', { name }) as HTMLInputElement;

beforeEach(() => {
  vi.clearAllMocks();
  generalSettingsApi.get.mockResolvedValue({ proposal_auto_approve_kinds: [], memory_generation_enabled: true });
});

describe('AutoApproveSettings', () => {
  it('offers the four low-risk kinds, all off by default, and only lists the others', async () => {
    render(<AutoApproveSettings />);
    await waitFor(() => expect(box('New memory').disabled).toBe(false));

    const boxes = screen.getAllByRole('checkbox') as HTMLInputElement[];
    expect(boxes.map((b) => b.closest('label')?.textContent)).toEqual([
      'New memory',
      'Memory update',
      'New runbook',
      'Runbook update',
    ]);
    expect(boxes.some((b) => b.checked)).toBe(false);

    expect(screen.getByText('Always needs an operator')).toBeTruthy();
    for (const label of ['New cron job', 'Cron job update', 'Skill prompt update']) {
      expect(screen.getByText(label)).toBeTruthy();
    }
  });

  it('saves only the clicked kind and shows the list the server returns', async () => {
    generalSettingsApi.get.mockResolvedValue({
      proposal_auto_approve_kinds: ['memory_new'],
      memory_generation_enabled: true,
    });
    // Another operator turned memory_new off after this page loaded.
    generalSettingsApi.update.mockResolvedValueOnce({
      proposal_auto_approve_kinds: ['runbook_update'],
      memory_generation_enabled: true,
    });
    render(<AutoApproveSettings />);
    await waitFor(() => expect(box('New memory').checked).toBe(true));

    fireEvent.click(box('Runbook update'));
    await waitFor(() => expect(box('Runbook update').checked).toBe(true));
    expect(generalSettingsApi.update).toHaveBeenLastCalledWith({
      proposal_auto_approve_changes: { runbook_update: true },
    });
    expect(box('New memory').checked).toBe(false);

    await waitFor(() => expect(box('Runbook update').disabled).toBe(false));
    generalSettingsApi.update.mockResolvedValueOnce({ proposal_auto_approve_kinds: [], memory_generation_enabled: true });
    fireEvent.click(box('Runbook update'));
    await waitFor(() => expect(box('Runbook update').checked).toBe(false));
    expect(generalSettingsApi.update).toHaveBeenLastCalledWith({
      proposal_auto_approve_changes: { runbook_update: false },
    });
  });

  it('keeps the stored value and shows the error when a save fails', async () => {
    generalSettingsApi.update.mockRejectedValue(new Error('not allowed'));
    render(<AutoApproveSettings />);
    await waitFor(() => expect(box('New memory').disabled).toBe(false));
    fireEvent.click(box('New memory'));
    expect(await screen.findByText('not allowed')).toBeTruthy();
    expect(box('New memory').checked).toBe(false);
  });

  it('says that memory proposals wait while memory generation is off', async () => {
    generalSettingsApi.get.mockResolvedValue({ proposal_auto_approve_kinds: [], memory_generation_enabled: false });
    render(<AutoApproveSettings />);
    expect(await screen.findByText(/Memory generation is off/)).toBeTruthy();
  });

  it.each([true, false])('follows a memory generation setting that became %s since the page loaded', async (now) => {
    generalSettingsApi.get.mockResolvedValue({ proposal_auto_approve_kinds: [], memory_generation_enabled: !now });
    generalSettingsApi.update.mockResolvedValue({
      proposal_auto_approve_kinds: ['memory_new'],
      memory_generation_enabled: now,
    });
    render(<AutoApproveSettings />);
    await waitFor(() => expect(box('New memory').disabled).toBe(false));
    expect(screen.queryByText(/Memory generation is off/) !== null).toBe(now);

    fireEvent.click(box('New memory'));
    await waitFor(() => expect(box('New memory').checked).toBe(true));
    expect(screen.queryByText(/Memory generation is off/) !== null).toBe(!now);
  });
});
