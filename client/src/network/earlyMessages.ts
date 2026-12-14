type Handler = (payload: any) => void;

interface MessageBus {
  on(type: string, cb: Handler): void;
  off(type: string, cb: Handler): void;
}

export interface HeldMessage {
  type: string;
  payload: unknown;
}

/**
 * Holds messages that arrive between game_start and the game scene being
 * ready to listen. Phaser boots asynchronously, so a match that ends (or a
 * spectator_info that arrives) within those first milliseconds would
 * otherwise be missed and leave the player on a frozen canvas.
 */
export class EarlyMessages {
  private readonly types: string[];
  private held: HeldMessage[] = [];
  private stopListening: (() => void) | null = null;

  constructor(types: string[]) {
    this.types = types;
  }

  /** Starts holding messages, dropping any held for an earlier match. */
  start(socket: MessageBus): void {
    this.stop();
    this.held = [];
    const handlers = this.types.map((type) => {
      const cb: Handler = (payload) => this.held.push({ type, payload });
      socket.on(type, cb);
      return [type, cb] as const;
    });
    this.stopListening = () => {
      for (const [type, cb] of handlers) socket.off(type, cb);
    };
  }

  /** Stops holding messages and returns the ones held, in arrival order. */
  take(): HeldMessage[] {
    this.stop();
    const held = this.held;
    this.held = [];
    return held;
  }

  /** Stops holding messages and drops any held, for a scene that will never be created. */
  discard(): void {
    this.stop();
    this.held = [];
  }

  private stop(): void {
    this.stopListening?.();
    this.stopListening = null;
  }
}
