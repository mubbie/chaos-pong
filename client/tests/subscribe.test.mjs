import { test } from 'node:test';
import assert from 'node:assert/strict';
import { subscribeForScene } from '../src/network/subscribe.ts';

class Bus {
  listeners = new Map();
  on(type, cb) { (this.listeners.get(type) ?? this.listeners.set(type, new Set()).get(type)).add(cb); }
  off(type, cb) { this.listeners.get(type)?.delete(cb); }
  emit(type, payload) { for (const cb of [...(this.listeners.get(type) ?? [])]) cb(payload); }
  count() { let n = 0; for (const s of this.listeners.values()) n += s.size; return n; }
}

for (const event of ['shutdown', 'destroy']) {
  test(`scene handlers are removed on ${event}`, () => {
    const socket = new Bus();
    const events = new Bus();
    events.once = (e, fn) => events.on(e, fn);
    const seen = [];
    subscribeForScene(socket, events, { rematch_status: (p) => seen.push(p) });
    socket.emit('rematch_status', 1);
    events.emit(event);
    socket.emit('rematch_status', 2);
    assert.deepEqual(seen, [1]);
    assert.equal(socket.count(), 0);
    assert.equal(events.count(), 0);
  });
}
