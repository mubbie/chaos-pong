type Handler = (payload: any) => void;

interface MessageBus {
  on(type: string, cb: Handler): void;
  off(type: string, cb: Handler): void;
}

interface SceneEvents {
  once(event: string, fn: () => void): unknown;
  off(event: string, fn: () => void): unknown;
}

/**
 * Subscribes handlers to server messages for the life of a scene. They are
 * removed when the scene shuts down (another scene starts) and when its
 * game is destroyed, which emits 'destroy' but not 'shutdown'; a handler
 * left behind would touch the scene's destroyed objects on the next
 * message. Returns a function that removes them early.
 */
export function subscribeForScene(socket: MessageBus, events: SceneEvents, handlers: Record<string, Handler>): () => void {
  let subscribed = true;
  const unsubscribe = () => {
    if (!subscribed) return;
    subscribed = false;
    for (const [type, cb] of Object.entries(handlers)) socket.off(type, cb);
    events.off('shutdown', unsubscribe);
    events.off('destroy', unsubscribe);
  };
  for (const [type, cb] of Object.entries(handlers)) socket.on(type, cb);
  events.once('shutdown', unsubscribe);
  events.once('destroy', unsubscribe);
  return unsubscribe;
}
