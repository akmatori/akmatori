import { useState, useEffect, useCallback } from 'react';
import { useLatestRef } from '../../hooks/useLatestRef';
import { Save, Plus, Trash2, Edit2, X, ChevronDown, ChevronRight, Zap } from 'lucide-react';
import LoadingSpinner from '../LoadingSpinner';
import ErrorMessage from '../ErrorMessage';
import { SuccessMessage } from '../ErrorMessage';
import { getErrorMessage } from '../../utils/errors';
import { llmSettingsApi } from '../../api/client';
import type { LLMConfig, LLMProvider, LLMTestResult, ThinkingLevel } from '../../types';
import { MODEL_SUGGESTIONS } from './llmModelSuggestions';
import {
  PI_VERSION,
  clampThinkingLevel,
  describeModel,
  filterModels,
  isListedModel,
  knownModel,
  otherCatalogModels,
  recommendedModel,
  supportedThinkingLevels,
} from './modelCatalog';

// Show the model filter only for long lists (OpenRouter has ~400 ids).
const MODEL_FILTER_MIN = 50;
import CodexAccount from './CodexAccount';
import {
  EMPTY_SAMPLING_FORM,
  SAMPLING_BOUNDS,
  dehydrateSamplingForCreate,
  dehydrateSamplingForUpdate,
  describeSampling,
  hasSamplingOverrides,
  hydrateSampling,
  validateSampling,
  type SamplingFormState,
  type SamplingParamKey,
} from './samplingParamsHelpers';

const THINKING_LEVELS: { value: ThinkingLevel; label: string }[] = [
  { value: 'off', label: 'Off' },
  { value: 'minimal', label: 'Minimal' },
  { value: 'low', label: 'Low' },
  { value: 'medium', label: 'Medium (Default)' },
  { value: 'high', label: 'High' },
  { value: 'xhigh', label: 'Extra High' },
  { value: 'max', label: 'Max' },
];

const PROVIDER_OPTIONS: { value: LLMProvider; label: string }[] = [
  { value: 'openai', label: 'OpenAI' },
  { value: 'openai-codex', label: 'Codex Subscription' },
  { value: 'anthropic', label: 'Anthropic' },
  { value: 'google', label: 'Google' },
  { value: 'openrouter', label: 'OpenRouter' },
  { value: 'custom', label: 'Custom' },
];

// Providers no longer offered for new configs. Existing configs that use them
// still work and still show their label.
const LEGACY_PROVIDER_OPTIONS: { value: LLMProvider; label: string }[] = [
  { value: 'nvidia', label: 'NVIDIA NIM' },
  { value: 'minimax', label: 'MiniMax' },
  { value: 'ant-ling', label: 'Ant Ling' },
];

const PROVIDER_LABELS: Record<string, string> = Object.fromEntries(
  [...PROVIDER_OPTIONS, ...LEGACY_PROVIDER_OPTIONS].map((o) => [o.value, o.label])
);

interface LLMSettingsSectionProps {
  onStatusChange?: (status: 'configured' | 'not-configured') => void;
}

type FormMode = 'closed' | 'create' | 'edit';

interface FormState {
  name: string;
  provider: LLMProvider;
  apiKey: string;
  model: string;
  thinkingLevel: ThinkingLevel;
  baseUrl: string;
  sampling: SamplingFormState;
  // Subagent override. Blank model = same as parent; blank level = same as parent.
}

const emptyForm: FormState = {
  name: '',
  provider: 'openai',
  apiKey: '',
  model: recommendedModel('openai'),
  thinkingLevel: 'medium',
  baseUrl: '',
  sampling: EMPTY_SAMPLING_FORM,
};

// Order the sampling inputs are rendered in.
const SAMPLING_FIELDS: { key: SamplingParamKey; hint: string }[] = [
  { key: 'temperature', hint: 'Higher is more random. Blank = provider default.' },
  { key: 'top_p', hint: 'Nucleus sampling cutoff. Blank = provider default.' },
  { key: 'top_k', hint: 'Anthropic and Google only; ignored by OpenAI.' },
  { key: 'max_tokens', hint: 'Output cap per request. Blank = model default.' },
];

export default function LLMSettingsSection({ onStatusChange }: LLMSettingsSectionProps) {
  const [configs, setConfigs] = useState<LLMConfig[]>([]);
  const [activeId, setActiveId] = useState<number>(0);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [success, setSuccess] = useState<string | null>(null);

  const [formMode, setFormMode] = useState<FormMode>('closed');
  const [editingId, setEditingId] = useState<number | null>(null);
  const [form, setForm] = useState<FormState>(emptyForm);
  // "Other (enter manually)" was chosen: keep the text input open while the
  // operator types, even when the text happens to match a catalog id.
  const [manualEntry, setManualEntry] = useState(false);
  const [modelFilter, setModelFilter] = useState('');
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [deleteConfirmId, setDeleteConfirmId] = useState<number | null>(null);
  // The last test and the form values it ran with. No result yet = running.
  const [test, setTest] = useState<{ form: FormState; result?: LLMTestResult } | null>(null);

  const onStatusChangeRef = useLatestRef(onStatusChange);

  const loadConfigs = useCallback(async (showSpinner = true) => {
    try {
      if (showSpinner) setLoading(true);
      const data = await llmSettingsApi.list();
      setConfigs(data.configs || []);
      setActiveId(data.active_id);
      setError(null);
      const activeConfig = (data.configs || []).find(c => c.id === data.active_id);
      const isConfigured = activeConfig?.is_configured ?? false;
      onStatusChangeRef.current?.(isConfigured ? 'configured' : 'not-configured');
    } catch (err) {
      setError('Failed to load LLM settings');
      console.error(err);
    } finally {
      if (showSpinner) setLoading(false);
    }
  }, [onStatusChangeRef]);

  useEffect(() => {
    void loadConfigs();
  }, [loadConfigs]);

  const refreshCodexConfigs = useCallback(() => {
    void loadConfigs(false);
  }, [loadConfigs]);

  const showSuccess = (msg: string) => {
    setSuccess(msg);
    setTimeout(() => setSuccess(null), 3000);
  };

  const openCreateForm = () => {
    setForm(emptyForm);
    setManualEntry(false);
    setModelFilter('');
    setFormMode('create');
    setEditingId(null);
    setShowAdvanced(false);
    setError(null);
  };

  const openEditForm = (config: LLMConfig) => {
    const sampling = hydrateSampling(config);
    setForm({
      name: config.name,
      provider: config.provider,
      apiKey: '',
      model: config.model,
      thinkingLevel: config.thinking_level || 'medium',
      baseUrl: config.base_url || '',
      sampling,
    });
    // A saved id that is not an option stays editable as text.
    setManualEntry(!isListedModel(config.provider, config.model));
    setModelFilter('');
    setFormMode('edit');
    setEditingId(config.id);
    setShowAdvanced(!!config.base_url || (config.thinking_level && config.thinking_level !== 'medium')
      || hasSamplingOverrides(sampling)
      || config.provider === 'nvidia' || config.provider === 'minimax' || config.provider === 'ant-ling');
    setError(null);
  };

  const closeForm = () => {
    setFormMode('closed');
    setEditingId(null);
    setError(null);
  };

  // A model change moves the thinking level to one the new model accepts.
  // Opening a saved config does not: its saved level stays as it is.
  const setModel = (model: string) => {
    setForm(prev => ({
      ...prev,
      model,
      thinkingLevel: clampThinkingLevel(prev.thinkingLevel, supportedThinkingLevels(prev.provider, model)),
    }));
  };

  const handleFormProviderChange = (provider: LLMProvider) => {
    const model = recommendedModel(provider);
    setManualEntry(false);
    setModelFilter('');
    setForm(prev => ({
      ...prev,
      provider,
      model,
      thinkingLevel: clampThinkingLevel(prev.thinkingLevel, supportedThinkingLevels(provider, model)),
    }));
  };

  const handleSave = async () => {
    const isCodex = form.provider === 'openai-codex';
    const samplingError = isCodex ? undefined : validateSampling(form.sampling);
    if (samplingError) {
      setError(samplingError);
      return;
    }
    try {
      setSaving(true);
      setError(null);

      if (formMode === 'create') {
        await llmSettingsApi.create({
          provider: form.provider,
          name: form.name,
          api_key: isCodex ? undefined : form.apiKey || undefined,
          model: form.model || undefined,
          thinking_level: form.thinkingLevel || undefined,
          base_url: isCodex ? undefined : form.baseUrl || undefined,
          ...(isCodex ? {} : dehydrateSamplingForCreate(form.sampling)),
        });
        showSuccess('Configuration created');
      } else if (formMode === 'edit' && editingId) {
        const updates: Record<string, string | number | null | undefined> = {
          // Blank boxes send explicit nulls so clearing an override sticks.
          ...(isCodex ? {} : dehydrateSamplingForUpdate(form.sampling)),
        };
        updates.name = form.name;
        updates.model = form.model;
        updates.thinking_level = form.thinkingLevel;
        if (!isCodex) {
          updates.base_url = form.baseUrl;
          if (form.apiKey && !form.apiKey.startsWith('****')) {
            updates.api_key = form.apiKey;
          }
        }
        await llmSettingsApi.update(editingId, updates);
        showSuccess('Configuration updated');
      }

      closeForm();
      await loadConfigs();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to save configuration'));
    } finally {
      setSaving(false);
    }
  };

  const handleTest = async () => {
    const samplingError = validateSampling(form.sampling);
    if (samplingError) {
      setError(samplingError);
      return;
    }
    setError(null);
    setTest({ form });
    let result: LLMTestResult;
    try {
      result = await llmSettingsApi.test({
        id: editingId ?? undefined,
        provider: form.provider,
        api_key: form.apiKey && !form.apiKey.startsWith('****') ? form.apiKey : undefined,
        model: form.model,
        thinking_level: form.thinkingLevel,
        base_url: form.baseUrl,
        ...dehydrateSamplingForUpdate(form.sampling),
      });
    } catch (err) {
      result = { ok: false, message: getErrorMessage(err, 'The test could not be started') };
    }
    setTest({ form, result });
  };

  const handleDelete = async (id: number) => {
    try {
      setSaving(true);
      setError(null);
      await llmSettingsApi.delete(id);
      setDeleteConfirmId(null);
      showSuccess('Configuration deleted');
      await loadConfigs();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to delete configuration'));
    } finally {
      setSaving(false);
    }
  };

  const handleFallback = async (id: number, set: boolean) => {
    try {
      setSaving(true);
      setError(null);
      if (set) {
        await llmSettingsApi.setFallback(id);
        showSuccess('Fallback configuration set');
      } else {
        await llmSettingsApi.clearFallback(id);
        showSuccess('Fallback configuration removed');
      }
      await loadConfigs();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to change the fallback configuration'));
    } finally {
      setSaving(false);
    }
  };

  const handleActivate = async (id: number) => {
    try {
      setSaving(true);
      setError(null);
      await llmSettingsApi.activate(id);
      showSuccess('Configuration activated');
      await loadConfigs();
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to activate configuration'));
    } finally {
      setSaving(false);
    }
  };

  const getApiKeyPlaceholder = (p: LLMProvider): string => {
    switch (p) {
      case 'openai': return 'sk-...';
      case 'anthropic': return 'sk-ant-...';
      case 'google': return 'AIza...';
      case 'openrouter': return 'sk-or-...';
      case 'nvidia': return 'nvapi-...';
      case 'minimax': return 'Enter MiniMax API key';
      case 'ant-ling': return 'Enter Ant Ling API key';
      default: return 'Enter API key';
    }
  };

  const showBaseUrl = form.provider === 'custom' || form.provider === 'openrouter'
    || form.provider === 'nvidia' || form.provider === 'minimax' || form.provider === 'ant-ling';

  if (loading) {
    return <LoadingSpinner />;
  }

  const activeConfig = configs.find(c => c.id === activeId);
  const otherConfigs = configs.filter(c => (c.is_configured || c.provider === 'openai-codex') && c.id !== activeId);
  const fallbackConfig = configs.find(c => c.fallback && c.id !== activeId && c.is_configured);
  const hasConfigured = configs.some(c => c.is_configured);

  const renderForm = () => {
    const isCreate = formMode === 'create';
    const currentProvider = form.provider;
    const isCodex = currentProvider === 'openai-codex';
    const testing = test !== null && !test.result;
    // Every edit makes a new form object, so an old result never stands next to new values.
    const testResult = test?.form === form ? test.result : undefined;
    const suggestions = MODEL_SUGGESTIONS[currentProvider] || [];
    const otherModels = otherCatalogModels(currentProvider);
    // The filter never hides the selected model.
    const filtered = filterModels(otherModels, modelFilter);
    const selectedOther = otherModels.find((m) => m.id === form.model);
    const shownOthers = selectedOther && !filtered.includes(selectedOther)
      ? [selectedOther, ...filtered]
      : filtered;
    const modelKnown = currentProvider === 'custom' || !!knownModel(currentProvider, form.model);
    const supportedLevels = supportedThinkingLevels(currentProvider, form.model);
    const thinkingOptions = THINKING_LEVELS.filter(
      (level) => !supportedLevels || supportedLevels.includes(level.value) || level.value === form.thinkingLevel,
    );

    return (
      <div className="bg-surface border border-line rounded-lg p-5 space-y-4">
        <div className="flex items-center justify-between">
          <h3 className="text-sm font-semibold text-fg">
            {isCreate ? 'New LLM configuration' : 'Edit LLM configuration'}
          </h3>
          <button onClick={closeForm} className="text-gray-400 hover:text-fg">
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Provider (only on create) */}
        {isCreate && (
          <div>
            <label className="block text-sm font-medium text-fg mb-1.5">
              Provider <span className="text-red-500">*</span>
            </label>
            <div className="grid grid-cols-2 sm:grid-cols-3 gap-2">
              {PROVIDER_OPTIONS.map((opt) => (
                <button
                  key={opt.value}
                  type="button"
                  onClick={() => handleFormProviderChange(opt.value)}
                  className={`flex items-center justify-center p-2 rounded-lg border text-sm transition-colors ${
                    currentProvider === opt.value
                      ? 'bg-primary-50 dark:bg-primary-900/20 border-primary-300 dark:border-primary-700 text-primary-700 dark:text-primary-300 font-medium'
                      : 'bg-surface border-line hover:bg-surface-2 text-fg'
                  }`}
                >
                  {opt.label}
                </button>
              ))}
            </div>
          </div>
        )}

        {/* Name */}
        <div>
          <label className="block text-sm font-medium text-fg mb-1.5">
            Name <span className="text-red-500">*</span>
          </label>
          <input
            type="text"
            value={form.name}
            onChange={(e) => setForm(prev => ({ ...prev, name: e.target.value }))}
            placeholder={`e.g., ${PROVIDER_LABELS[currentProvider] || currentProvider} Production`}
            className="input-field"
            maxLength={100}
          />
        </div>

        {/* API Key */}
        {!isCodex && <div>
          <label className="block text-sm font-medium text-fg mb-1.5">
            API Key {isCreate && <span className="text-red-500">*</span>}
          </label>
          <input
            type="password"
            value={form.apiKey}
            onChange={(e) => setForm(prev => ({ ...prev, apiKey: e.target.value }))}
            placeholder={!isCreate && editingId
              ? configs.find(c => c.id === editingId)?.api_key || getApiKeyPlaceholder(currentProvider)
              : getApiKeyPlaceholder(currentProvider)
            }
            className="input-field"
          />
          {!isCreate && editingId && (
            <p className="mt-1 text-xs text-fg-subtle">
              Leave blank to keep existing key
            </p>
          )}
        </div>}

        {/* Model Selection */}
        <div>
          <label className="block text-sm font-medium text-fg mb-1.5">
            Model
          </label>
          {suggestions.length > 0 || otherModels.length > 0 ? (
            <div>
              {otherModels.length > MODEL_FILTER_MIN && (
                <input
                  type="search"
                  value={modelFilter}
                  onChange={(e) => setModelFilter(e.target.value)}
                  placeholder={`Filter ${otherModels.length} models by id or name`}
                  aria-label="Filter models"
                  className="input-field mb-2"
                />
              )}
              <select
                value={manualEntry ? '__custom__' : form.model}
                onChange={(e) => {
                  if (e.target.value === '__custom__') {
                    setManualEntry(true);
                    setModel('');
                  } else {
                    setManualEntry(false);
                    setModel(e.target.value);
                  }
                }}
                className="input-field"
              >
                {suggestions.length > 0 && (
                  <optgroup label="Suggested">
                    {suggestions.map((s) => (
                      <option key={s.value} value={s.value}>{s.label}</option>
                    ))}
                  </optgroup>
                )}
                {shownOthers.length > 0 && (
                  <optgroup label={`All models in pi ${PI_VERSION} (${shownOthers.length}${modelFilter.trim() ? ` of ${otherModels.length}` : ''})`}>
                    {shownOthers.map((m) => (
                      <option key={m.id} value={m.id}>{m.id} · {describeModel(m, currentProvider)}</option>
                    ))}
                  </optgroup>
                )}
                {isCodex && manualEntry && form.model && (
                  <option value="__custom__">Custom: {form.model}</option>
                )}
                {!isCodex && <option value="__custom__">Other (enter manually)</option>}
              </select>
              {!isCodex && manualEntry && (
                <input
                  type="text"
                  value={form.model}
                  onChange={(e) => setModel(e.target.value)}
                  placeholder="Enter model name"
                  className="input-field mt-2"
                />
              )}
            </div>
          ) : (
            <input
              type="text"
              value={form.model}
              onChange={(e) => setModel(e.target.value)}
              placeholder="Enter model name"
              className="input-field"
            />
          )}
          {form.model && !modelKnown && (
            <p className="mt-1 text-xs text-amber-600 dark:text-amber-400">
              {form.model} is not in pi {PI_VERSION}&apos;s catalog: the worker guesses its limits and has no catalog price for it.
            </p>
          )}
        </div>

        {/* Advanced Settings Toggle */}
        <button
          type="button"
          onClick={() => setShowAdvanced(!showAdvanced)}
          className="flex items-center gap-2 text-sm text-fg-muted hover:text-gray-900 dark:hover:text-gray-200 transition-colors"
        >
          {showAdvanced ? <ChevronDown className="w-4 h-4" /> : <ChevronRight className="w-4 h-4" />}
          Advanced settings
          {(form.thinkingLevel !== 'medium' || (!isCodex && (form.baseUrl || hasSamplingOverrides(form.sampling)))) && (
            <span className="text-xs text-primary-600 dark:text-primary-400">(customized)</span>
          )}
        </button>

        {showAdvanced && (
          <div className="space-y-4 pl-4 border-l-2 border-line">
            <div>
              <label className="block text-sm font-medium text-fg mb-1.5">
                Thinking Level
              </label>
              <select
                value={form.thinkingLevel}
                onChange={(e) => setForm(prev => ({ ...prev, thinkingLevel: e.target.value as ThinkingLevel }))}
                className="input-field"
              >
                {thinkingOptions.map((level) => (
                  <option key={level.value} value={level.value}>
                    {level.label}
                    {supportedLevels && !supportedLevels.includes(level.value) ? ' (not supported: pi uses the nearest level)' : ''}
                  </option>
                ))}
              </select>
              <p className="mt-1 text-xs text-fg-subtle">
                Controls how much the model reasons before responding
              </p>
            </div>

            {showBaseUrl && (
              <div>
                <label className="block text-sm font-medium text-fg mb-1.5">
                  Base URL
                </label>
                <input
                  type="text"
                  value={form.baseUrl}
                  onChange={(e) => setForm(prev => ({ ...prev, baseUrl: e.target.value }))}
                  placeholder={currentProvider === 'openrouter' ? 'https://openrouter.ai/api/v1' : 'https://your-endpoint.example.com/v1'}
                  className="input-field"
                />
                <p className="mt-1 text-xs text-fg-subtle">
                  {currentProvider === 'openrouter'
                    ? 'OpenRouter API endpoint (defaults to https://openrouter.ai/api/v1)'
                    : 'Custom OpenAI-compatible API endpoint'}
                </p>
              </div>
            )}

            {/* Sampling parameters — every box is optional. */}
            {!isCodex && <div>
              <div className="flex items-baseline justify-between mb-1.5">
                <span className="text-sm font-medium text-fg">
                  Sampling parameters
                </span>
                {hasSamplingOverrides(form.sampling) && (
                  <button
                    type="button"
                    onClick={() => setForm(prev => ({ ...prev, sampling: EMPTY_SAMPLING_FORM }))}
                    className="text-xs text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200"
                  >
                    Clear all
                  </button>
                )}
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                {SAMPLING_FIELDS.map(({ key, hint }) => {
                  const bounds = SAMPLING_BOUNDS[key];
                  return (
                    <div key={key}>
                      <label className="block text-xs font-medium text-fg-muted mb-1">
                        {bounds.label}
                      </label>
                      <input
                        type="number"
                        inputMode={bounds.integer ? 'numeric' : 'decimal'}
                        step={bounds.integer ? 1 : 0.05}
                        min={bounds.min}
                        max={bounds.max}
                        value={form.sampling[key]}
                        onChange={(e) => setForm(prev => ({
                          ...prev,
                          sampling: { ...prev.sampling, [key]: e.target.value },
                        }))}
                        placeholder="Provider default"
                        className="input-field"
                      />
                      <p className="mt-1 text-xs text-fg-subtle">{hint}</p>
                    </div>
                  );
                })}
              </div>
              <p className="mt-2 text-xs text-fg-subtle">
                Leave blank to send no value and let the provider decide — this is the default.
                Applies to investigations and to internal one-shot calls (titles, alert
                extraction, correlation). Anthropic ignores temperature, Top P, and Top K while
                extended thinking is enabled.
              </p>
            </div>}
          </div>
        )}

        {testResult && (
          <div role="status">
            {testResult.ok
              ? <SuccessMessage message={testResult.message} dismissible={false} />
              : <ErrorMessage message={testResult.message} />}
          </div>
        )}

        {/* Test / Save / Cancel */}
        <div className="flex flex-wrap items-center justify-end gap-3 pt-3 border-t border-line">
          {isCodex ? (
            <p className="mr-auto text-xs text-fg-subtle">
              No test for a Codex subscription: the ChatGPT account box above shows whether you are signed in.
            </p>
          ) : (
            <div className="mr-auto flex items-center gap-3">
              <button
                type="button"
                onClick={handleTest}
                disabled={testing || saving || (isCreate && !form.apiKey) || (currentProvider === 'custom' && !form.baseUrl.trim())}
                className="btn btn-secondary"
              >
                <Zap className="w-4 h-4" />
                {testing ? 'Testing...' : 'Test'}
              </button>
              <span className="text-xs text-fg-subtle">Sends one short request, billed by the provider. Saves nothing.</span>
            </div>
          )}
          <button onClick={closeForm} className="btn btn-secondary" disabled={saving}>
            Cancel
          </button>
          <button
            onClick={handleSave}
            disabled={saving || !form.name.trim() || (isCreate && !isCodex && !form.apiKey)}
            className="btn btn-primary"
          >
            <Save className="w-4 h-4" />
            {saving ? 'Saving...' : isCreate ? 'Create' : 'Save'}
          </button>
        </div>
      </div>
    );
  };

  return (
    <div className="space-y-5">
      {error && <ErrorMessage message={error} />}
      {success && <SuccessMessage message={success} />}

      {((formMode !== 'closed' && form.provider === 'openai-codex')
        || configs.some(c => c.provider === 'openai-codex')) && (
        <CodexAccount onConnectionChange={refreshCodexConfigs} />
      )}

      {/* Create/Edit Form */}
      {formMode !== 'closed' && renderForm()}

      {/* Active Provider hero card */}
      {activeConfig && activeConfig.is_configured ? (
        <div className="rounded-lg border-l-4 border-l-primary-500 border border-line bg-primary-50 dark:bg-primary-900/20 p-4">
          <div className="flex items-center justify-between">
            <div className="min-w-0 flex-1">
              <div className="flex items-center gap-2">
                <span className="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium bg-primary-100 dark:bg-primary-800 text-primary-700 dark:text-primary-300">
                  Active
                </span>
                <span className="text-xs font-medium text-fg-subtle">
                  {PROVIDER_LABELS[activeConfig.provider] || activeConfig.provider}
                </span>
              </div>
              <p className="text-sm font-semibold text-fg mt-1">
                {activeConfig.name}
              </p>
              <p className="text-xs text-fg-subtle mt-0.5">
                {activeConfig.model || 'No model set'}
                {activeConfig.thinking_level && activeConfig.thinking_level !== 'medium' && ` \u00B7 Thinking: ${activeConfig.thinking_level}`}
                {activeConfig.base_url && ` \u00B7 Custom URL`}
                {describeSampling(activeConfig) && ` \u00B7 ${describeSampling(activeConfig)}`}
              </p>
              {activeConfig.model_in_catalog === false && (
                <p className="text-xs text-amber-600 dark:text-amber-400 mt-0.5">
                  Model not in pi {PI_VERSION}&apos;s catalog: limits are guessed, no catalog price
                </p>
              )}
              <p className="text-xs text-fg-subtle mt-1">
                {fallbackConfig
                  ? `Fallback: ${fallbackConfig.name} (${fallbackConfig.model || 'no model set'}) — used when this provider fails with a server or connection error`
                  : 'No fallback set. Mark another configuration as fallback to keep runs working when this provider is down.'}
              </p>
            </div>
            <button
              onClick={() => openEditForm(activeConfig)}
              disabled={saving || formMode !== 'closed'}
              className="p-1.5 rounded text-gray-400 hover:text-fg hover:bg-surface-2 transition-colors"
              title="Edit"
            >
              <Edit2 className="w-4 h-4" />
            </button>
          </div>
        </div>
      ) : activeConfig && !activeConfig.is_configured ? (
        <div className="rounded-lg border border-yellow-300 dark:border-yellow-600 bg-yellow-50 dark:bg-yellow-900/20 p-4">
          <p className="text-sm text-yellow-700 dark:text-yellow-400">
            {activeConfig.provider === 'openai-codex'
              ? 'Connect ChatGPT to use your active Codex configuration.'
              : 'Your active LLM provider has no API key configured.'}
          </p>
          <button
            onClick={() => openEditForm(activeConfig)}
            disabled={saving || formMode !== 'closed'}
            className="mt-2 text-sm font-medium text-yellow-700 dark:text-yellow-400 underline hover:no-underline"
          >
            Configure it now
          </button>
        </div>
      ) : null}

      {/* Other configured providers */}
      {otherConfigs.length > 0 && (
        <div>
          <h3 className="text-xs font-semibold text-fg-subtler mb-2">
            Other LLM Configurations
          </h3>
          <div className="space-y-2">
            {otherConfigs.map((config) => (
              <div
                key={config.id}
                className="relative flex items-center justify-between p-4 rounded-lg border bg-surface border-line transition-colors"
              >
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2">
                    <span className="text-sm font-medium text-fg truncate">
                      {config.name}
                    </span>
                    <span className="text-xs text-fg-subtle">
                      {PROVIDER_LABELS[config.provider] || config.provider}
                    </span>
                    {config.fallback && (
                      <span className="inline-flex items-center px-2 py-0.5 rounded text-xs font-medium bg-yellow-100 dark:bg-yellow-900/30 text-yellow-800 dark:text-yellow-300">
                        Fallback
                      </span>
                    )}
                  </div>
                  <p className="text-xs text-fg-subtle mt-0.5">
                    {config.model || 'No model set'}
                    {config.thinking_level && config.thinking_level !== 'medium' && ` \u00B7 Thinking: ${config.thinking_level}`}
                    {config.base_url && ` \u00B7 Custom URL`}
                    {describeSampling(config) && ` \u00B7 ${describeSampling(config)}`}
                  </p>
                  {config.model_in_catalog === false && (
                    <p className="text-xs text-amber-600 dark:text-amber-400 mt-0.5">
                      Model not in pi {PI_VERSION}&apos;s catalog: limits are guessed, no catalog price
                    </p>
                  )}
                </div>
                <div className="flex items-center gap-1 ml-3">
                  <button
                    onClick={() => handleActivate(config.id)}
                    disabled={saving || !config.is_configured}
                    className="px-2.5 py-1 rounded text-xs font-medium text-primary-600 dark:text-primary-400 bg-primary-50 dark:bg-primary-900/20 hover:bg-primary-100 dark:hover:bg-primary-900/40 transition-colors"
                  >
                    Activate
                  </button>
                  <button
                    onClick={() => handleFallback(config.id, !config.fallback)}
                    disabled={saving || (!config.is_configured && !config.fallback)}
                    className="px-2.5 py-1 rounded text-xs font-medium text-fg-muted bg-surface-2 hover:text-fg transition-colors"
                    title={config.fallback
                      ? 'Stop using this configuration as the fallback'
                      : 'Use this configuration when the active one fails with a server or connection error'}
                  >
                    {config.fallback ? 'Remove fallback' : 'Use as fallback'}
                  </button>
                  <button
                    onClick={() => openEditForm(config)}
                    disabled={saving || formMode !== 'closed'}
                    className="p-1.5 rounded text-gray-400 hover:text-fg hover:bg-surface-2 transition-colors"
                    title="Edit"
                  >
                    <Edit2 className="w-4 h-4" />
                  </button>
                  {deleteConfirmId === config.id ? (
                    <div className="flex items-center gap-1">
                      <button
                        onClick={() => handleDelete(config.id)}
                        disabled={saving}
                        className="px-2 py-1 rounded text-xs font-medium text-state-fail bg-state-fail/10 hover:bg-red-100 dark:hover:bg-red-900/40 transition-colors"
                      >
                        Confirm
                      </button>
                      <button
                        onClick={() => setDeleteConfirmId(null)}
                        className="px-2 py-1 rounded text-xs text-gray-500 hover:text-fg transition-colors"
                      >
                        Cancel
                      </button>
                    </div>
                  ) : (
                    <button
                      onClick={() => setDeleteConfirmId(config.id)}
                      disabled={saving || formMode !== 'closed'}
                      className="p-1.5 rounded text-gray-400 hover:text-red-500 hover:bg-surface-2 transition-colors"
                      title="Delete"
                    >
                      <Trash2 className="w-4 h-4" />
                    </button>
                  )}
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Add Configuration button */}
      {formMode === 'closed' && (
        <button onClick={openCreateForm} className="btn btn-primary">
          <Plus className="w-4 h-4" />
          Add Configuration
        </button>
      )}

      {!hasConfigured && formMode === 'closed' && (
        <p className="text-sm text-fg-subtle text-center py-6">
          No LLM providers configured yet. Add one to get started.
        </p>
      )}
    </div>
  );
}
