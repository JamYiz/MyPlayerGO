import type { MetaView } from '../types/app';

/** A file without a match is asked for again when it is shown this much
 * later: its source may only have been away (Go tries one again after ten
 * minutes; one that knows no such film isn't asked before a day). */
const ASK_AGAIN_MS = 15 * 60_000;

/** Whether to ask for a file: never answered, or a miss (a poster of its own
 * included) from a while ago. */
export function shouldAsk(known: MetaView | null | undefined, askedAt: number | undefined, now: number): boolean {
  if (known === undefined) return true;
  return (known === null || known.source === 'local') && askedAt !== undefined && now - askedAt >= ASK_AGAIN_MS;
}
