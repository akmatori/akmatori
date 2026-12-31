import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import CronJobForm from './CronJobForm';
import type { CronJob, LLMConfig } from '../../types';
import type { CronJobFormState } from './cronJobHelpers';

const llmSettingsApi = vi.hoisted(() => ({ list: vi.fn() }));

vi.mock('../../api/client', () => ({ llmSettingsApi }));
vi.mock('../channels/ChannelPicker', () => ({ default: () => null }));

const job: CronJob = {
  id: 1,
  uuid: 'cron-1',
  name: 'Digest',
  schedule: '*/15 * * * *',
  prompt: 'Summarise',
  is_system: false,
  channel_id: null,
  enabled: true,
  post_results: false,
  last_run_status: '',
  last_run_error: '',
  created_at: '',
  updated_at: '',
  channel: null,
  tools_enabled: false,
  builtin_tools: ['incidents'],
};

const llm = (id: number, name: string, enabled: boolean) =>
  ({ id, name, provider: 'openai', model: `${name}-model`, enabled }) as LLMConfig;

beforeEach(() => {
  llmSettingsApi.list.mockReset();
  llmSettingsApi.list.mockResolvedValue({
    configs: [llm(1, 'strong', true), llm(2, 'cheap', true), llm(3, 'old', false)],
    active_id: 1,
    fallback_id: 0,
  });
});

const checked = (label: string) => (screen.getByLabelText(label) as HTMLInputElement).checked;

function renderForm(props: Partial<React.ComponentProps<typeof CronJobForm>> = {}) {
  const onSave = vi.fn<(f: CronJobFormState) => void>();
  render(
    <MemoryRouter>
      <CronJobForm isCreating onSave={onSave} onCancel={() => {}} {...props} />
    </MemoryRouter>,
  );
  return onSave;
}

describe('CronJobForm tool fields', () => {
  it('sends the create defaults: connector tools on, events + runbooks + memory', async () => {
    const onSave = renderForm();
    fireEvent.change(screen.getByPlaceholderText(/Morning incident digest/), { target: { value: 'Job' } });
    fireEvent.change(screen.getByPlaceholderText(/What should the cron-agent do/), { target: { value: 'Do it' } });

    expect(checked('Allow connector tools')).toBe(true);
    expect(checked('Events')).toBe(true);
    expect(checked('Runbooks')).toBe(true);
    expect(checked('Memory')).toBe(true);
    expect(checked('Incidents')).toBe(false);
    expect(checked('Proposals')).toBe(false);

    fireEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(onSave).toHaveBeenCalled());
    const form = onSave.mock.calls[0][0];
    expect(form.tools_enabled).toBe(true);
    expect(form.builtin_tools).toEqual(['events', 'runbooks', 'memory']);
  });

  it('sends the toggled values in display order', async () => {
    const onSave = renderForm();
    fireEvent.change(screen.getByPlaceholderText(/Morning incident digest/), { target: { value: 'Job' } });
    fireEvent.change(screen.getByPlaceholderText(/What should the cron-agent do/), { target: { value: 'Do it' } });

    fireEvent.click(screen.getByLabelText('Allow connector tools'));
    fireEvent.click(screen.getByLabelText('Proposals'));
    fireEvent.click(screen.getByLabelText('Runbooks'));
    fireEvent.click(screen.getByLabelText('Incidents'));

    fireEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(onSave).toHaveBeenCalled());
    const form = onSave.mock.calls[0][0];
    expect(form.tools_enabled).toBe(false);
    expect(form.builtin_tools).toEqual(['events', 'memory', 'incidents', 'proposals']);
  });

  it('loads the values of an existing job and can clear the list', async () => {
    const onSave = renderForm({ isCreating: false, initial: job });
    expect(checked('Allow connector tools')).toBe(false);
    expect(checked('Incidents')).toBe(true);
    expect(checked('Events')).toBe(false);

    fireEvent.click(screen.getByLabelText('Incidents'));
    fireEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(onSave).toHaveBeenCalled());
    expect(onSave.mock.calls[0][0].builtin_tools).toEqual([]);
    expect(onSave.mock.calls[0][0].tools_enabled).toBe(false);
  });
});

describe('CronJobForm model select', () => {
  const select = () => screen.getByLabelText('Model') as HTMLSelectElement;
  const optionLabels = () => Array.from(select().options).map((o) => o.textContent);
  const save = async (onSave: ReturnType<typeof renderForm>) => {
    fireEvent.click(screen.getByRole('button', { name: /Save/ }));
    await waitFor(() => expect(onSave).toHaveBeenCalled());
    return onSave.mock.calls[0][0];
  };

  it('defaults to the active config and lists the enabled configs', async () => {
    const onSave = renderForm({ isCreating: false, initial: job });
    await screen.findByRole('option', { name: 'cheap (openai/cheap-model)' });
    expect(optionLabels()).toEqual([
      'Active config (default)',
      'strong (openai/strong-model)',
      'cheap (openai/cheap-model)',
    ]);
    expect((await save(onSave)).llm_config_id).toBeNull();
  });

  it('sends the chosen config', async () => {
    const onSave = renderForm({ isCreating: false, initial: job });
    await screen.findByRole('option', { name: 'cheap (openai/cheap-model)' });
    fireEvent.change(select(), { target: { value: '2' } });
    expect((await save(onSave)).llm_config_id).toBe(2);
  });

  it('goes back to the active config', async () => {
    const saved = { id: 2, name: 'cheap', provider: 'openai', model: 'cheap-model' };
    const onSave = renderForm({ isCreating: false, initial: { ...job, llm_config_id: 2, llm_config: saved } });
    await screen.findByRole('option', { name: 'strong (openai/strong-model)' });
    expect(select().value).toBe('2');
    fireEvent.change(select(), { target: { value: '' } });
    expect((await save(onSave)).llm_config_id).toBeNull();
  });

  it('keeps a saved config that is now disabled, and marks it', async () => {
    const saved = { id: 3, name: 'old', provider: 'openai', model: 'old-model' };
    const onSave = renderForm({ isCreating: false, initial: { ...job, llm_config_id: 3, llm_config: saved } });
    await screen.findByRole('option', { name: 'old (openai/old-model) — disabled' });
    expect(select().value).toBe('3');
    expect((await save(onSave)).llm_config_id).toBe(3);
  });

  it('keeps the saved config when the list does not load', async () => {
    llmSettingsApi.list.mockRejectedValue(new Error('boom'));
    const saved = { id: 2, name: 'cheap', provider: 'openai', model: 'cheap-model' };
    const onSave = renderForm({ isCreating: false, initial: { ...job, llm_config_id: 2, llm_config: saved } });
    expect(await screen.findByText('boom')).toBeTruthy();
    expect(select().value).toBe('2');
    expect((await save(onSave)).llm_config_id).toBe(2);
  });
});
