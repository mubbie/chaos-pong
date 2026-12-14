import { test } from 'node:test';
import assert from 'node:assert/strict';
import { createStatsPoller } from '../src/network/stats.ts';

test('stats are not fetched while hidden or while a request is in flight', async () => {
  let visible = true;
  let calls = 0;
  let release;
  const rendered = [];
  const refresh = createStatsPoller({
    fetchStats: () => {
      calls++;
      return new Promise((resolve) => { release = resolve; });
    },
    shouldPoll: () => visible,
    render: (html) => rendered.push(html),
  });

  const first = refresh();
  await refresh(); // overlaps the first request
  assert.equal(calls, 1);
  release('<span>1 online</span>');
  await first;
  assert.deepEqual(rendered, ['<span>1 online</span>']);

  visible = false; // lobby hidden during a match
  await refresh();
  assert.equal(calls, 1);

  visible = true;
  const third = refresh();
  release(null); // server not OK: keep the last value
  await third;
  assert.equal(calls, 2);
  assert.deepEqual(rendered, ['<span>1 online</span>']);
});

test('a failed request does not stop later polls', async () => {
  let calls = 0;
  const refresh = createStatsPoller({
    fetchStats: async () => { calls++; throw new Error('offline'); },
    shouldPoll: () => true,
    render: () => {},
  });
  await refresh();
  await refresh();
  assert.equal(calls, 2);
});
