/**
 * How long an agent run waits for an LLM provider. Used for pi's request
 * timeout and for undici's two limits: the wait for the response headers and
 * the silence between two parts of the body. undici's own default is 5 minutes,
 * which cut off slow models before pi's limit.
 */
export const PROVIDER_TIMEOUT_MS = 600_000;
