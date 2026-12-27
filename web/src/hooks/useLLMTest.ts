import { useState } from 'react';
import { llmSettingsApi } from '../api/client';
import type { LLMTestResult, TestLLMConfigRequest } from '../types';
import { getErrorMessage } from '../utils/errors';

// State of an LLM test button. `input` is what the user typed: a result is only
// returned while it is unchanged, so it never stands next to newer values.
export function useLLMTest<T>(input: T) {
  // The last test and the input it ran with. No result yet = running.
  const [test, setTest] = useState<{ input: T; result?: LLMTestResult } | null>(null);

  const run = async (request: TestLLMConfigRequest) => {
    setTest({ input });
    let result: LLMTestResult;
    try {
      result = await llmSettingsApi.test(request);
    } catch (err) {
      result = { ok: false, message: getErrorMessage(err, 'The test could not be started') };
    }
    setTest({ input, result });
  };

  return {
    testing: test !== null && !test.result,
    result: test?.input === input ? test.result : undefined,
    run,
  };
}
