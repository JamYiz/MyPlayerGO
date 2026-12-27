import { useEffect, useSyncExternalStore, type RefObject } from 'react';
import { desktopBridge } from '../../lib/bridge';

/* Full screen, the subtitles move above the bars while they show
   (internal/mpv/sublift.go). Not while their style is being set: they lie
   then where they will. */

let styling = 0;
const listeners = new Set<() => void>();
const change = (n: number) => {
  styling += n;
  listeners.forEach((f) => f());
};

/** The style of the subtitles is on screen to be changed. */
export function useSubStyling() {
  useEffect(() => {
    change(1);
    return () => change(-1);
  }, []);
}

/** The bars' fade out (.chrome-fade): the subtitles come down after it. */
const FADE_MS = 300;
/** Between the bars and the text, and the bar's own padding above its buttons. */
const GAP = 10;
const PAD = 8;

/** Tells mpv how far up the bars reach. on: full screen over a film; shown: the bars. */
export function useSubBar(bar: RefObject<HTMLElement | null>, on: boolean, shown: boolean) {
  const free = useSyncExternalStore(
    (f) => {
      listeners.add(f);
      return () => listeners.delete(f);
    },
    () => styling === 0,
  );
  useEffect(() => {
    if (!on) return;
    let sent = -1;
    const send = (v: number) => {
      if (v === sent) return;
      sent = v;
      void desktopBridge.mpvSetSubBar(v).catch(() => {});
    };
    const el = bar.current;
    if (!shown || !free || !el) {
      const t = window.setTimeout(() => send(0), free ? FADE_MS : 0);
      return () => window.clearTimeout(t);
    }
    const measure = () => send(Math.round(((el.offsetHeight - PAD + GAP) / Math.max(1, window.innerHeight)) * 1000) / 1000);
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    window.addEventListener('resize', measure);
    return () => {
      ro.disconnect();
      window.removeEventListener('resize', measure);
    };
  }, [bar, on, shown, free]);
  // The full-screen page goes: Go puts them back too, as the window changes.
  useEffect(() => (on ? () => void desktopBridge.mpvSetSubBar(0).catch(() => {}) : undefined), [on]);
}
