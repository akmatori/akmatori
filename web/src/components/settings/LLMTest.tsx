import { Zap } from 'lucide-react';
import type { LLMTestResult } from '../../types';
import ErrorMessage, { SuccessMessage } from '../ErrorMessage';

export function LLMTestButton({ testing, disabled, onClick }: { testing: boolean; disabled: boolean; onClick: () => void }) {
  return (
    <div className="mr-auto flex items-center gap-3">
      <button type="button" onClick={onClick} disabled={testing || disabled} className="btn btn-secondary">
        <Zap className="w-4 h-4" />
        {testing ? 'Testing...' : 'Test'}
      </button>
      <span className="text-xs text-fg-subtle">Sends one short request, billed by the provider. Saves nothing.</span>
    </div>
  );
}

export function LLMTestResultMessage({ result }: { result?: LLMTestResult }) {
  if (!result) return null;
  return (
    <div role="status">
      {result.ok
        ? <SuccessMessage message={result.message} dismissible={false} />
        : <ErrorMessage message={result.message} />}
    </div>
  );
}
