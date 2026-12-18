import { describe, expect, it } from 'vitest';
import { hasOwnSSHSection, settingsForUpdate } from './toolFormTypes';

describe('SSH fields of the tool form', () => {
  it('keeps the key list of the ssh type out of the inputs and the update', () => {
    expect(hasOwnSSHSection('ssh', 'ssh_keys')).toBe(true);
    expect(settingsForUpdate('ssh', { ssh_keys: [], ssh_hosts: [] })).toEqual({ ssh_hosts: [] });
  });

  it('treats ssh_keys of a connector type as an ordinary field', () => {
    expect(hasOwnSSHSection('billing', 'ssh_keys')).toBe(false);
    const settings = { base_url: 'https://billing', ssh_keys: '' };
    expect(settingsForUpdate('billing', settings)).toEqual(settings);
  });
});
