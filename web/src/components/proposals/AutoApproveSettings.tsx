import { useEffect, useState } from 'react';
import { generalSettingsApi } from '../../api/client';
import type { ProposalKind } from '../../types';
import { getErrorMessage } from '../../utils/errors';
import { AUTO_APPROVABLE_KINDS, OPERATOR_ONLY_KINDS, kindConfig } from './proposalHelpers';

// AutoApproveSettings picks the proposal kinds that are applied without an
// operator (GeneralSettings.proposal_auto_approve_kinds, none by default).
// Saves on toggle.
export default function AutoApproveSettings() {
  const [kinds, setKinds] = useState<ProposalKind[] | null>(null);
  const [memoryGeneration, setMemoryGeneration] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let cancelled = false;
    generalSettingsApi
      .get()
      .then((s) => {
        if (cancelled) return;
        setKinds(s.proposal_auto_approve_kinds ?? []);
        setMemoryGeneration(s.memory_generation_enabled);
      })
      .catch((err) => {
        if (!cancelled) setError(getErrorMessage(err, 'Failed to load the auto-approve setting'));
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const toggle = async (kind: ProposalKind) => {
    if (kinds === null || saving) return;
    setSaving(true);
    setError('');
    try {
      // Only the clicked kind: the page can be older than the stored list.
      const saved = await generalSettingsApi.update({
        proposal_auto_approve_changes: { [kind]: !kinds.includes(kind) },
      });
      setKinds(saved.proposal_auto_approve_kinds ?? []);
      setMemoryGeneration(saved.memory_generation_enabled);
    } catch (err) {
      setError(getErrorMessage(err, 'Failed to save the auto-approve setting'));
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="space-y-5">
      <fieldset>
        <legend className="text-sm font-semibold text-fg">Auto-approve</legend>
        <p className="mt-1 mb-3 text-xs text-fg-subtle">
          After a successful improvement-evaluator run, its proposals of the selected kinds are applied without
          an operator, at most 5 per run. Proposals with no evidence incident or with an edited draft, and
          changes to memories that an operator owns, stay pending. Applied proposals stay in the list with
          their diff.
        </p>
        {AUTO_APPROVABLE_KINDS.map((kind) => (
          <label key={kind} className="flex items-center gap-2 mb-2 text-sm text-fg">
            <input
              type="checkbox"
              checked={kinds?.includes(kind) ?? false}
              onChange={() => void toggle(kind)}
              disabled={kinds === null || saving}
              className="h-4 w-4 rounded border-gray-300 text-blue-600 focus:ring-blue-500"
            />
            {kindConfig(kind).label}
          </label>
        ))}
        {!memoryGeneration && (
          <p className="text-xs text-fg-subtle">
            Memory generation is off, so memory proposals are not auto-approved.
          </p>
        )}
        {error && <p className="mt-1 text-xs text-state-fail">{error}</p>}
      </fieldset>

      <div className="border-t border-line pt-4">
        <h3 className="text-sm font-semibold text-fg mb-3">Always needs an operator</h3>
        <ul className="space-y-2">
          {OPERATOR_ONLY_KINDS.map(({ kind, risk }) => (
            <li key={kind} className="text-sm text-fg">
              {kindConfig(kind).label}
              <span className="block text-xs text-fg-subtle">{risk}</span>
            </li>
          ))}
        </ul>
      </div>
    </div>
  );
}
