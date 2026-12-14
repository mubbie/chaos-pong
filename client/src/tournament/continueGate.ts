import type { TournamentStatePayload } from '../types/messages';

/** Identifies a point in the bracket: the round and every result so far. */
function bracketPosition(s: TournamentStatePayload): string {
  return [s.code, s.state, s.semiFinal1?.winnerId, s.semiFinal2?.winnerId, s.finalMatch?.winnerId, s.activeRoomId]
    .map((v) => v ?? '')
    .join('|');
}

/**
 * Tracks the host's CONTINUE click so the button shows STARTING... until
 * the server acts on it. Any change in the bracket (a match starting, or a
 * player forfeiting before their match could start) ends the wait, so the
 * host is offered CONTINUE again whenever the server is waiting for it.
 */
export class ContinueGate {
  private sentAt: string | null = null;

  markSent(state: TournamentStatePayload): void {
    this.sentAt = bracketPosition(state);
  }

  reset(): void {
    this.sentAt = null;
  }

  /** Whether a CONTINUE sent at this same bracket position is still pending. */
  pending(state: TournamentStatePayload): boolean {
    if (this.sentAt !== null && this.sentAt !== bracketPosition(state)) {
      this.sentAt = null;
    }
    return this.sentAt !== null;
  }
}
