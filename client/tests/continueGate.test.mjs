import { test } from 'node:test';
import assert from 'node:assert/strict';
import { ContinueGate } from '../src/tournament/continueGate.ts';

test('host is offered CONTINUE again after a pre-match forfeit', () => {
  const sf1 = {
    code: 'ABCD', state: 1, participants: [], hostId: 'h', waitingForContinue: true,
    semiFinal1: { player1: { id: 'a', name: 'A' }, player2: { id: 'b', name: 'B' } },
  };
  const gate = new ContinueGate();
  assert.equal(gate.pending(sf1), false);
  gate.markSent(sf1);
  assert.equal(gate.pending(sf1), true); // same position: still starting

  // B had disconnected, so the server recorded a forfeit and waits again.
  const sf2 = { ...sf1, state: 2, semiFinal1: { ...sf1.semiFinal1, winnerId: 'a', p1Score: 1 } };
  assert.equal(gate.pending(sf2), false);
  assert.equal(gate.pending(sf1), false);
});
