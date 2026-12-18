import { describe, expect, it } from 'vitest';
import type { Memory, MemoryRef } from '../../types';
import { filterByEvidence, filterMemories, groupByScope, linkifyRefs, memoryEvidence, usageLabel } from './memoryHelpers';

function mem(id: number, scope: string, name: string, updated: string, extra: Partial<Memory> = {}): Memory {
  return {
    id,
    scope,
    type: 'fact',
    name,
    description: `${name} description`,
    body: '',
    created_at: updated,
    updated_at: updated,
    ...extra,
  };
}

describe('groupByScope', () => {
  it('puts global first, then scopes alphabetically, newest memory first', () => {
    const groups = groupByScope([
      mem(1, 'redis', 'r-old', '2026-10-01T00:00:00Z'),
      mem(2, 'global', 'g', '2026-10-02T00:00:00Z'),
      mem(3, 'postgres', 'p', '2026-10-03T00:00:00Z'),
      mem(4, 'redis', 'r-new', '2026-10-04T00:00:00Z'),
    ]);
    expect(groups.map((g) => g.scope)).toEqual(['global', 'postgres', 'redis']);
    expect(groups[2].memories.map((m) => m.name)).toEqual(['r-new', 'r-old']);
  });

  it('returns no groups for no memories', () => {
    expect(groupByScope([])).toEqual([]);
  });
});

describe('filterMemories', () => {
  const list = [
    mem(1, 'global', 'redis-port', '2026-10-01T00:00:00Z', { body: 'listens on 16379' }),
    mem(2, 'global', 'dns', '2026-10-01T00:00:00Z', { description: 'Resolvers on EDGE hosts' }),
  ];

  it('matches name, description and body case-insensitively', () => {
    expect(filterMemories(list, 'REDIS').map((m) => m.id)).toEqual([1]);
    expect(filterMemories(list, 'edge').map((m) => m.id)).toEqual([2]);
    expect(filterMemories(list, '16379').map((m) => m.id)).toEqual([1]);
  });

  it('keeps everything for an empty query', () => {
    expect(filterMemories(list, '  ')).toBe(list);
  });
});

describe('linkifyRefs', () => {
  const refs: MemoryRef[] = [
    { raw: 'dns-resolvers', kind: 'memory', scope: 'global', name: 'dns-resolvers', memory_id: 7, exists: true },
    { raw: 'topology.pdf', kind: 'file', name: 'topology.pdf', exists: true },
    { raw: 'gone', kind: 'memory', scope: 'global', name: 'gone', exists: false },
    { raw: '../etc/passwd', kind: 'invalid', exists: false },
  ];

  it('links existing targets and marks missing ones', () => {
    const body = 'See [[dns-resolvers]], [[ topology.pdf ]], [[gone]] and [[../etc/passwd]].';
    expect(linkifyRefs(body, refs)).toBe(
      'See [dns-resolvers](/settings/memory?memory=7), [topology.pdf](/context), `[[gone]]` _(missing)_ and [[../etc/passwd]].',
    );
  });

  it('leaves a body without refs unchanged', () => {
    expect(linkifyRefs('plain text', [])).toBe('plain text');
  });
});

describe('evidence', () => {
  it('reads a row without a grade as unverified (the backfill default)', () => {
    expect(memoryEvidence(mem(1, 'global', 'old', '2026-10-01T00:00:00Z'))).toBe('unverified');
    expect(memoryEvidence(mem(2, 'global', 'ok', '2026-10-01T00:00:00Z', { evidence: 'confirmed' }))).toBe('confirmed');
  });

  it('filters by grade and keeps everything for all', () => {
    const list = [
      mem(1, 'global', 'a', '2026-10-01T00:00:00Z', { evidence: 'confirmed' }),
      mem(2, 'global', 'b', '2026-10-01T00:00:00Z', { evidence: 'observed' }),
      mem(3, 'global', 'c', '2026-10-01T00:00:00Z'),
    ];
    expect(filterByEvidence(list, 'all')).toHaveLength(3);
    expect(filterByEvidence(list, 'unverified').map((m) => m.name)).toEqual(['c']);
    expect(filterByEvidence(list, 'confirmed').map((m) => m.name)).toEqual(['a']);
  });
});

describe('usageLabel', () => {
  const ago = () => '2h ago';
  it('describes never, once, many and search-only', () => {
    expect(usageLabel({}, ago)).toBe('never used');
    expect(usageLabel({ use_count: 1, last_used_at: 'x' }, ago)).toBe('used once, 2h ago');
    expect(usageLabel({ use_count: 5, last_used_at: 'x' }, ago)).toBe('used 5×, 2h ago');
    expect(usageLabel({ use_count: 0, last_used_at: 'x' }, ago)).toBe('seen in search, 2h ago');
  });
  it('says in how many incidents', () => {
    expect(usageLabel({ use_count: 1, last_used_at: 'x', incident_count: 1 }, ago)).toBe('used once, 2h ago · used in 1 incident');
    expect(usageLabel({ use_count: 5, last_used_at: 'x', incident_count: 3 }, ago)).toBe('used 5×, 2h ago · used in 3 incidents');
  });
  it('does not place the uses by request runs in the incidents', () => {
    // One read in an incident, four by request runs: use_count has all five.
    expect(usageLabel({ use_count: 5, last_used_at: 'x', incident_count: 1 }, ago)).toBe('used 5×, 2h ago · used in 1 incident');
  });
});
