// Polls the live stats line (players online, games, queue).

export interface StatsPollerOptions {
  /** Returns the stats fragment, or null when the server did not answer OK. */
  fetchStats: () => Promise<string | null>;
  /** Whether the line is on screen; nothing is fetched while it is not. */
  shouldPoll: () => boolean;
  render: (html: string) => void;
}

/**
 * Returns a function that refreshes the stats once. Calls made while a
 * request is still in flight, or while the line is not on screen, do nothing.
 */
export function createStatsPoller(options: StatsPollerOptions): () => Promise<void> {
  let inFlight = false;
  return async () => {
    if (inFlight || !options.shouldPoll()) return;
    inFlight = true;
    try {
      const html = await options.fetchStats();
      if (html !== null) options.render(html);
    } catch {
      // Offline or restarting; keep the last value and try again later.
    } finally {
      inFlight = false;
    }
  };
}
