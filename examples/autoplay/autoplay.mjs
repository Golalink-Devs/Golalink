// Autoplay for a Discord music bot on top of Golalink's recommendations.
//
// Golalink only answers the question "what could come next?". This helper keeps
// the history that answer depends on, and the bot decides whether anything is
// queued at all. It has no dependencies and needs Node.js 18 or newer.

export class Autoplay {
  #guilds = new Map();

  /**
   * @param {object} options
   * @param {string} options.url       Node address, such as http://127.0.0.1:2333
   * @param {string} options.password  Node password
   * @param {number} [options.historySize=100]  Played tracks remembered per guild
   * @param {number} [options.seeds=3]          Latest tracks used as seeds
   * @param {number} [options.maxInARow=50]     Automatic tracks before somebody has to queue one
   * @param {string[]} [options.providers]      Providers to try first
   */
  constructor({ url, password, historySize = 100, seeds = 3, maxInARow = 50, providers = [], fetch = globalThis.fetch }) {
    Object.assign(this, { url: url.replace(/\/$/, ""), password, historySize, seeds, maxInARow, providers, fetch });
  }

  #guild(id) {
    if (!this.#guilds.has(id)) this.#guilds.set(id, { history: [], automatic: 0 });
    return this.#guilds.get(id);
  }

  /** Call whenever a track starts, whoever queued it. */
  remember(guildId, encoded) {
    const { history } = this.#guild(guildId);
    const at = history.indexOf(encoded);
    if (at >= 0) history.splice(at, 1);
    history.push(encoded);
    if (history.length > this.historySize) history.shift();
  }

  /** Call when a person queues something, which restarts the automatic count. */
  userQueued(guildId) {
    this.#guild(guildId).automatic = 0;
  }

  /** Call when the player is destroyed. */
  forget(guildId) {
    this.#guilds.delete(guildId);
  }

  /**
   * Returns raw Lavalink tracks to queue, best first. An empty array means stop:
   * nothing has played yet, nobody has queued anything for a long time, or no
   * provider had anything new.
   */
  async next(guildId, count = 1) {
    const guild = this.#guild(guildId);
    const room = Math.min(count, this.maxInARow - guild.automatic);
    if (guild.history.length === 0 || room < 1) return [];

    const response = await this.fetch(`${this.url}/v4/recommendations`, {
      method: "POST",
      headers: { Authorization: this.password, "Content-Type": "application/json" },
      body: JSON.stringify({
        // Several recent seeds, the newest first, keep one odd song from
        // steering everything after it.
        seedTracks: guild.history.slice(-this.seeds).reverse(),
        excludeTracks: guild.history,
        limit: room,
        providers: this.providers,
      }),
      signal: AbortSignal.timeout(15_000),
    });
    if (!response.ok) {
      const { message } = await response.json().catch(() => ({}));
      throw new Error(`recommendations failed: ${message ?? response.status}`);
    }
    const { tracks } = await response.json();
    guild.automatic += tracks.length;
    return tracks;
  }
}
