/* 开场 and 散场 as they are edited: a date and a time of day, typed or picked. */

const two = (n: number) => String(n).padStart(2, '0');

export function dateText(ms: number): string {
  const d = new Date(ms);
  return `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())}`;
}

export function timeText(ms: number): string {
  const d = new Date(ms);
  return `${two(d.getHours())}:${two(d.getMinutes())}`;
}

/** ms on the day typed ("2026-12-14", "2026/12/14", "12-14" of the same
 * year), at its own time of day; null when it is no date. */
export function withDate(ms: number, text: string): number | null {
  const n = text.trim().split(/\D+/).filter(Boolean).map(Number);
  const old = new Date(ms);
  if (n.length === 2) n.unshift(old.getFullYear());
  const [y, m, d] = n;
  if (n.length !== 3 || y < 1900 || y > 9999) return null;
  const at = new Date(y, m - 1, d, old.getHours(), old.getMinutes());
  return at.getMonth() === m - 1 && at.getDate() === d ? at.getTime() : null;
}

/** ms at the time typed ("21:37", "21.37", "2137", "9"), on its own day. */
export function withTime(ms: number, text: string): number | null {
  const s = text.trim().replace(/：/g, ':');
  const m = /^(\d{1,2})(?:\D+(\d{1,2}))?$/.exec(s) ?? /^(\d{1,2})(\d{2})$/.exec(s);
  if (!m) return null;
  const h = Number(m[1]);
  const min = Number(m[2] ?? 0);
  if (h > 23 || min > 59) return null;
  const d = new Date(ms);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate(), h, min).getTime();
}

export interface Times {
  start: number;
  end: number;
}

/** A new start or end. A start moved past the end takes the end along (it
 * stays as long as it was); an end before the start is left for the user. */
export function moveTime(t: Times, which: keyof Times, at: number): Times {
  if (which === 'start') return { start: at, end: at > t.end ? at + Math.max(0, t.end - t.start) : t.end };
  // Within the minute it began in: not before it.
  return { start: t.start, end: timeText(at) === timeText(t.start) && dateText(at) === dateText(t.start) ? Math.max(at, t.start) : at };
}

/** The days a month's calendar shows, whole weeks; first is the weekday it
 * starts with (0 Sunday). */
export function monthDays(year: number, month: number, first: number): Date[] {
  const lead = (new Date(year, month, 1).getDay() - first + 7) % 7;
  const count = Math.ceil((lead + new Date(year, month + 1, 0).getDate()) / 7) * 7;
  return Array.from({ length: count }, (_, i) => new Date(year, month, 1 - lead + i));
}
