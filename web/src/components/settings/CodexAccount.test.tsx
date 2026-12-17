import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';

const codexAuthApi = vi.hoisted(() => ({
  status: vi.fn(),
  start: vi.fn(),
  cancel: vi.fn(),
  disconnect: vi.fn(),
}));

vi.mock('../../api/client', () => ({ codexAuthApi }));

import CodexAccount from './CodexAccount';

beforeEach(() => {
  vi.clearAllMocks();
});

describe('CodexAccount', () => {
  it.each([
    { connected: true, button: 'Disconnect' },
    { connected: false, button: 'Connect ChatGPT' },
  ])('explains the quota and the fallback (connected: $connected)', async ({ connected, button }) => {
    codexAuthApi.status.mockResolvedValue({ connected, pending: false });
    render(<CodexAccount onConnectionChange={vi.fn()} />);
    await screen.findByText(button);

    expect(screen.getByText(/Only the ChatGPT subscription is supported/)).toBeTruthy();
    expect(screen.getByText(/quota is separate from OpenAI API credits/)).toBeTruthy();
    expect(screen.getByText(/sign-in is missing or cannot be refreshed when a run starts.*fallback configuration.*paid API key/)).toBeTruthy();
    expect(screen.getByText(/While the account is shown as disconnected.*do not use the fallback/)).toBeTruthy();
  });
});
