import { useState, useEffect, useCallback, useMemo } from 'react';
import { toolsApi, toolTypesApi } from '../api/client';
import type { ToolInstance, ToolType } from '../types';
import { EMPTY_TOOL_FORM, type ToolFormData, type ToolSchema } from '../components/tools/toolFormTypes';
import { getErrorMessage } from '../utils/errors';
import { creatableToolTypes, scopedTools, type PartScope } from '../components/connectors/partScope';

const MANAGED_SETTINGS_FIELDS = ['ssh_keys'];

export function useToolManagement(scope?: PartScope) {
  const [tools, setTools] = useState<ToolInstance[]>([]);
  const [toolTypes, setToolTypes] = useState<ToolType[]>([]);
  const [toolSchemas, setToolSchemas] = useState<Record<string, ToolSchema>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [editingTool, setEditingTool] = useState<ToolInstance | null>(null);
  const [isCreating, setIsCreating] = useState(!!scope?.startCreating);
  const [rawFormData, setFormData] = useState<ToolFormData>(EMPTY_TOOL_FORM);

  const loadData = useCallback(async () => {
    try {
      setLoading(true);
      setError('');
      const [toolsData, typesData, schemasData] = await Promise.all([
        toolsApi.list(),
        toolTypesApi.list(),
        fetch('/mcp/tools').then(res => res.json() as Promise<Record<string, ToolSchema>>),
      ]);
      setTools(toolsData);
      setToolTypes(typesData);
      setToolSchemas(schemasData);
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to load data'));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadData();
  }, [loadData]);

  const visibleTools = scopedTools(tools, scope);
  const creatableTypes = creatableToolTypes(toolTypes, scope);
  const onChange = scope?.onChange;
  const onCreated = scope?.onCreated;
  // A form opened before the types loaded has no type yet: use the first
  // type it may create.
  const firstTypeID = creatableTypes[0]?.id ?? 0;
  const formData: ToolFormData = useMemo(
    () =>
      isCreating && !rawFormData.tool_type_id && firstTypeID
        ? { ...rawFormData, tool_type_id: firstTypeID }
        : rawFormData,
    [isCreating, rawFormData, firstTypeID],
  );

  const handleCreate = useCallback(() => {
    setIsCreating(true);
    setFormData({
      ...EMPTY_TOOL_FORM,
      tool_type_id: creatableToolTypes(toolTypes, scope)[0]?.id || 0,
    });
    setEditingTool(null);
  }, [toolTypes, scope]);

  const handleEdit = useCallback((tool: ToolInstance) => {
    setEditingTool(tool);
    setFormData({
      tool_type_id: tool.tool_type_id,
      name: tool.name,
      logical_name: tool.logical_name || '',
      // A tool created without settings comes back with null.
      settings: (tool.settings as Record<string, unknown> | null) ?? {},
      enabled: tool.enabled,
    });
    setIsCreating(false);
  }, []);

  const handleSave = useCallback(async () => {
    try {
      setError('');

      if (!formData.name.trim()) {
        setError('Name is required');
        return;
      }

      if (isCreating) {
        if (!formData.tool_type_id) {
          setError('Choose a tool type');
          return;
        }
        const created = await toolsApi.create({
          tool_type_id: formData.tool_type_id,
          name: formData.name,
          settings: formData.settings,
          connector_uuid: scope?.connectorUUID || undefined,
        });
        if (scope && !onCreated) {
          // Inside an existing connector: open the new tool at once, so a
          // failed reload does not show "No tool yet" again.
          handleEdit(created);
          loadData();
          onChange?.();
          return;
        }
        onCreated?.(created.id);
      } else if (editingTool) {
        const cleanSettings = { ...formData.settings };
        MANAGED_SETTINGS_FIELDS.forEach(field => delete cleanSettings[field]);

        // If the user renamed the tool, send empty logical_name so the backend
        // re-derives it from the new name. Otherwise preserve the existing slug.
        const nameChanged = formData.name !== editingTool.name;
        const updated = await toolsApi.update(editingTool.id, {
          name: formData.name,
          logical_name: nameChanged ? '' : (formData.logical_name || ''),
          settings: cleanSettings,
          enabled: formData.enabled,
        });
        if (scope) {
          // A connector holds one tool and shows its form all the time:
          // keep it open with the stored (masked) values.
          handleEdit(updated);
          loadData();
          onChange?.();
          return;
        }
      }

      setIsCreating(false);
      setEditingTool(null);
      setFormData(EMPTY_TOOL_FORM);
      loadData();
      onChange?.();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to save tool'));
    }
  }, [formData, isCreating, editingTool, loadData, scope, onChange, onCreated, handleEdit]);

  const handleDelete = useCallback(async (id: number) => {
    if (!confirm('Are you sure you want to delete this tool instance?')) return;

    try {
      setError('');
      await toolsApi.delete(id);
      loadData();
      onChange?.();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to delete tool'));
    }
  }, [loadData, onChange]);

  const onCancel = scope?.onCancel;
  const handleCancel = useCallback(() => {
    setIsCreating(false);
    setEditingTool(null);
    setFormData(EMPTY_TOOL_FORM);
    onCancel?.();
  }, [onCancel]);

  const updateSetting = useCallback((key: string, value: unknown) => {
    setFormData((prev) => ({
      ...prev,
      settings: {
        ...prev.settings,
        [key]: value,
      },
    }));
  }, []);

  const selectedType = toolTypes.find((t) => t.id === formData.tool_type_id);
  const selectedSchema = selectedType ? toolSchemas[selectedType.name] : null;

  return {
    tools: visibleTools,
    // Types offered in the "new tool" picker (scope- and MCP-filtered).
    toolTypes: creatableTypes,
    toolSchemas,
    loading,
    error,
    setError,
    editingTool,
    isCreating,
    formData,
    setFormData,
    selectedType,
    selectedSchema,
    handleCreate,
    handleEdit,
    handleSave,
    handleDelete,
    handleCancel,
    updateSetting,
    loadData,
  };
}
