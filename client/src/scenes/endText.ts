import type { GameEndPayload } from '../types/messages';

type EndResult = Pick<GameEndPayload, 'winnerName' | 'isSpectator' | 'isForfeit' | 'leaverName'>;

/**
 * Whether to show the "OPPONENT LEFT / You win by forfeit" overlay. Only
 * the player who won by forfeit gets it, never a spectator.
 */
export function showsForfeitWin(result: EndResult): boolean {
  return !!result.isForfeit && !result.isSpectator;
}

/** Headline and subtitle for a spectator's game-over screen. */
export function spectatorEndText(result: EndResult): { headline: string; subtitle: string } {
  if (!result.winnerName) {
    // Cancelled without a winner (a tournament player left).
    return { headline: 'MATCH ENDED', subtitle: result.leaverName ? `${result.leaverName} left` : 'A player left' };
  }
  const headline = `${result.winnerName} WINS!`;
  if (result.leaverName) {
    return { headline, subtitle: `${result.leaverName} left — won by forfeit` };
  }
  return { headline, subtitle: '' };
}
