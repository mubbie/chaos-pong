import { test } from 'node:test';
import assert from 'node:assert/strict';
import { EarlyMessages } from '../src/network/earlyMessages.ts';

class Bus {
  listeners = new Map();
  on(type, cb) { (this.listeners.get(type) ?? this.listeners.set(type, new Set()).get(type)).add(cb); }
  off(type, cb) { this.listeners.get(type)?.delete(cb); }
  emit(type, payload) { for (const cb of [...(this.listeners.get(type) ?? [])]) cb(payload); }
  count() { let n = 0; for (const s of this.listeners.values()) n += s.size; return n; }
}

test('messages that arrive before the scene is ready are held for it', () => {
  const socket = new Bus();
  const early = new EarlyMessages(['game_end', 'spectator_info']);
  early.start(socket);
  socket.emit('spectator_info', { p1Score: 1 });
  socket.emit('game_state', {});
  socket.emit('game_end', { winnerId: 'a' });
  assert.deepEqual(early.take(), [
    { type: 'spectator_info', payload: { p1Score: 1 } },
    { type: 'game_end', payload: { winnerId: 'a' } },
  ]);
  assert.equal(socket.count(), 0);
  socket.emit('game_end', {});
  assert.deepEqual(early.take(), []);

  // A new match drops what was held for the last one.
  early.start(socket);
  socket.emit('game_end', { winnerId: 'old' });
  early.start(socket);
  assert.deepEqual(early.take(), []);
  assert.equal(socket.count(), 0);
});

test('a game destroyed before its scene is ready stops holding messages', () => {
  const socket = new Bus();
  const early = new EarlyMessages(['game_end', 'spectator_info']);
  early.start(socket);
  socket.emit('game_end', { winnerId: 'a' });
  early.discard();
  assert.equal(socket.count(), 0);
  socket.emit('game_end', { winnerId: 'b' });
  assert.deepEqual(early.take(), []);
  early.discard(); // nothing held: a no-op
  assert.equal(socket.count(), 0);
});
