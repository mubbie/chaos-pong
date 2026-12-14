import { test } from 'node:test';
import assert from 'node:assert/strict';
import { SocketManager } from '../src/network/socket.ts';

test('reconnects cannot replace an active socket or replay stale events', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sockets = [];
  class FakeSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    readyState = 0;
    constructor() { sockets.push(this); }
    open() { this.readyState = 1; this.onopen(); }
    close() { this.readyState = 3; }
  }
  globalThis.WebSocket = FakeSocket;
  globalThis.location = { protocol: 'https:', host: 'example.test' };
  const manager = SocketManager.getInstance();
  manager.connect();
  manager.connect();
  assert.equal(sockets.length, 1);
  sockets[0].open();
  sockets[0].onclose();
  manager.connect();
  sockets[1].open();
  t.mock.timers.tick(1000);
  assert.equal(sockets.length, 2);
  manager.disconnect();
  assert.equal(manager.connected, false);
  manager.connect();
  sockets[2].open();
  sockets[1].onclose();
  t.mock.timers.tick(1000);
  assert.equal(manager.connected, true);
  assert.equal(sockets.length, 3);
  manager.disconnect();
});

test('a connection after a lost one is reported as a reconnect', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const sockets = [];
  class FakeSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    readyState = 0;
    constructor() { sockets.push(this); }
    open() { this.readyState = 1; this.onopen(); }
    close() { this.readyState = 3; }
  }
  globalThis.WebSocket = FakeSocket;
  globalThis.location = { protocol: 'http:', host: 'example.test' };
  const manager = SocketManager.getInstance();
  const events = [];
  const onReconnect = () => events.push('reconnected');
  const onConnect = () => events.push('connected');
  manager.on('_reconnected', onReconnect);
  manager.on('_connected', onConnect);
  t.after(() => {
    manager.off('_reconnected', onReconnect);
    manager.off('_connected', onConnect);
    manager.disconnect();
  });

  manager.connect();
  sockets.at(-1).open();
  sockets.at(-1).onclose(); // dropped mid-match
  t.mock.timers.tick(1000); // automatic reconnect
  sockets.at(-1).open();
  assert.deepEqual(events.slice(-3), ['connected', 'reconnected', 'connected']);
});
