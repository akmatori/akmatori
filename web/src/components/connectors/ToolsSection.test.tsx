import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import type { ToolInstance, ToolType } from '../../types';
import type { PartScope } from './partScope';

const toolsApi = vi.hoisted(() => ({ list: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn() }));
const toolTypesApi = vi.hoisted(() => ({ list: vi.fn() }));

vi.mock('../../api/client', () => ({ toolsApi, toolTypesApi }));

import ToolsSection from './ToolsSection';

const jiraType = { id: 5, name: 'jira', description: 'Jira issues', kind: '' } as ToolType;
const jiraTool = (over: Partial<ToolInstance> = {}): ToolInstance =>
  ({
    id: 11,
    tool_type_id: 5,
    tool_type: jiraType,
    name: 'Jira Cloud ICM',
    logical_name: 'jira-cloud-icm',
    settings: { url: 'https://example.atlassian.net' },
    enabled: true,
    connector_id: 7,
    ...over,
  }) as ToolInstance;

const scope: PartScope = { connectorId: 7, connectorUUID: 'c-7', allowedTypes: ['jira'] };

beforeEach(() => {
  vi.clearAllMocks();
  toolTypesApi.list.mockResolvedValue([jiraType]);
  vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ json: () => Promise.resolve({}) }));
});

describe('connector Configuration tab', () => {
  it('opens the one tool in the form, with no list, hint or delete button', async () => {
    toolsApi.list.mockResolvedValue([jiraTool(), jiraTool({ id: 12, name: 'Other', connector_id: 8 })]);
    render(<ToolsSection scope={scope} />);
    expect(await screen.findByText('Configuration')).toBeTruthy();
    expect(screen.getByDisplayValue('Jira Cloud ICM')).toBeTruthy();
    expect(screen.queryByText('Other')).toBeNull();
    expect(screen.queryByText(/holds one tool/)).toBeNull();
    expect(screen.queryByTitle('Delete')).toBeNull();
    expect(screen.queryByText('Add tool')).toBeNull();
  });

  it('keeps the form open after Save, and Reset puts the stored values back', async () => {
    toolsApi.list.mockResolvedValue([jiraTool()]);
    toolsApi.update.mockImplementation((_id: number, body: { name: string }) => Promise.resolve(jiraTool({ name: body.name })));
    render(<ToolsSection scope={scope} />);
    const name = await screen.findByDisplayValue('Jira Cloud ICM');

    fireEvent.change(name, { target: { value: 'Jira prod' } });
    fireEvent.click(screen.getByText('Save'));
    await waitFor(() => expect(toolsApi.update).toHaveBeenCalledTimes(1));
    expect(await screen.findByDisplayValue('Jira prod')).toBeTruthy();
    expect(screen.getByText('Configuration')).toBeTruthy();

    fireEvent.change(screen.getByDisplayValue('Jira prod'), { target: { value: 'typo' } });
    fireEvent.click(screen.getByText('Reset'));
    expect(screen.queryByDisplayValue('typo')).toBeNull();
    // Reset uses the stored (saved) copy, not the older list entry.
    expect(screen.getByDisplayValue('Jira prod')).toBeTruthy();
  });

  it('opens a tool stored without settings', async () => {
    toolsApi.list.mockResolvedValue([jiraTool({ settings: null as unknown as Record<string, unknown> })]);
    render(<ToolsSection scope={scope} />);
    expect(await screen.findByDisplayValue('Jira Cloud ICM')).toBeTruthy();
  });

  it('opens the created tool at once, even when the reload fails', async () => {
    toolsApi.list.mockResolvedValueOnce([]).mockRejectedValue(new Error('down'));
    toolsApi.create.mockResolvedValue(jiraTool({ name: 'New Jira' }));
    render(<ToolsSection scope={scope} />);
    fireEvent.click(await screen.findByText('Add tool'));
    fireEvent.change(screen.getByPlaceholderText(/Production Zabbix/), { target: { value: 'New Jira' } });
    fireEvent.click(screen.getByText('Save'));
    await waitFor(() => expect(toolsApi.create).toHaveBeenCalledWith(expect.objectContaining({ tool_type_id: 5, connector_uuid: 'c-7' })));
    expect(await screen.findByText('Configuration')).toBeTruthy();
    expect(screen.getByDisplayValue('New Jira')).toBeTruthy();
    expect(screen.queryByText('No tool yet')).toBeNull();
  });

  it('does not save a schema default the operator did not enter', async () => {
    // The gateway picks the ClickHouse port from ch_ssl_enabled when ch_port is not saved.
    const type = { id: 6, name: 'clickhouse', description: 'ClickHouse', kind: '' } as ToolType;
    const schema = {
      name: 'clickhouse',
      settings_schema: {
        type: 'object',
        properties: {
          ch_port: { type: 'integer', description: 'Port', default: 9000 },
          ch_ssl_enabled: { type: 'boolean', description: 'Enable SSL', default: false, advanced: true },
        },
      },
    };
    toolTypesApi.list.mockResolvedValue([type]);
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ json: () => Promise.resolve({ clickhouse: schema }) }));
    toolsApi.list.mockResolvedValue([]);
    toolsApi.create.mockResolvedValue(jiraTool({ tool_type_id: 6, tool_type: type, name: 'CH' }));
    render(<ToolsSection scope={{ ...scope, allowedTypes: ['clickhouse'] }} />);
    fireEvent.click(await screen.findByText('Add tool'));
    expect(screen.getByText('(default: 9000)')).toBeTruthy();
    fireEvent.change(screen.getByPlaceholderText(/Production Zabbix/), { target: { value: 'CH' } });
    fireEvent.click(screen.getByText(/Advanced Settings/));
    fireEvent.click(screen.getByLabelText('Enable SSL'));
    fireEvent.click(screen.getByText('Save'));
    await waitFor(() => expect(toolsApi.create).toHaveBeenCalledTimes(1));
    expect(toolsApi.create.mock.calls[0][0].settings).toEqual({ ch_ssl_enabled: true });
  });

  it('offers Add tool when the connector has no tool', async () => {
    toolsApi.list.mockResolvedValue([]);
    render(<ToolsSection scope={scope} />);
    expect(await screen.findByText('No tool yet')).toBeTruthy();
    fireEvent.click(screen.getByText('Add tool'));
    expect(screen.getByText('Add a tool')).toBeTruthy();
    fireEvent.click(screen.getByText('Cancel'));
    expect(screen.getByText('No tool yet')).toBeTruthy();
  });
});
