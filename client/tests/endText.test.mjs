import { test } from 'node:test';
import assert from 'node:assert/strict';
import { showsForfeitWin, spectatorEndText } from '../src/scenes/endText.ts';

test('spectators of a forfeit are never told they won', () => {
  // Even if a server marks the spectator copy as a forfeit.
  assert.equal(showsForfeitWin({ winnerName: 'B', isSpectator: true, isForfeit: true }), false);
  assert.equal(showsForfeitWin({ winnerName: 'B', isSpectator: true, leaverName: 'A' }), false);
  assert.equal(showsForfeitWin({ winnerName: 'B', isForfeit: true }), true);
  assert.equal(showsForfeitWin({ winnerName: 'B' }), false);
});

test('spectator game-over text names who left and who won', () => {
  assert.deepEqual(spectatorEndText({ winnerName: 'B', isSpectator: true, leaverName: 'A' }),
    { headline: 'B WINS!', subtitle: 'A left — won by forfeit' });
  assert.deepEqual(spectatorEndText({ winnerName: 'B', isSpectator: true }),
    { headline: 'B WINS!', subtitle: '' });
  assert.deepEqual(spectatorEndText({ winnerName: '', isSpectator: true }),
    { headline: 'MATCH ENDED', subtitle: 'A player left' });
});
