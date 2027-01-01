/**
 * Inertial (momentum) smooth wheel scrolling for discrete mouse wheels on
 * Windows and Linux.
 *
 * Physical mouse wheels emit discrete ~100px steps per notch that feel rigid
 * in WebView2. Intercepting vertical mouse-wheel events and driving scrollTop
 * with frame-rate-independent exponential damping creates a responsive initial
 * impulse followed by a short, velvety coast to rest — while leaving macOS
 * native scrolling, Windows Precision Touchpads, horizontal shelves, Ctrl+wheel
 * zoom, scrollbar dragging, keyboard navigation, and reduced-motion mode
 * completely untouched.
 */

const DAMPING = 7.2; // Exponential decay rate (1/s): crisp impulse + ~420ms velvety inertia tail (Lenis/macOS feel)
const WHEEL_MULTIPLIER = 1.25; // Slightly generous per-notch travel for effortless browsing
const LINE_PX = 38;
const SETTLE_EPS = 0.45;
const MAX_DT_SEC = 0.05;
const TRACKPAD_COOLDOWN_MS = 180;
const SCROLL_KEYS = new Set(['ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End', ' ']);

interface ScrollAnim {
  el: HTMLElement;
  current: number;
  target: number;
  lastWritten: number;
  lastTs: number;
  raf: number;
}

const isMacLike = (): boolean =>
  typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);

function motionReduced(): boolean {
  if (typeof document === 'undefined') return true;
  return document.documentElement.dataset.motion === 'reduced';
}

function normalizeDeltaY(e: WheelEvent, pageHeight: number): number {
  if (e.deltaMode === 1) return e.deltaY * LINE_PX;
  if (e.deltaMode === 2) return e.deltaY * Math.max(200, pageHeight * 0.85);
  return e.deltaY;
}

function canScrollInDirection(el: HTMLElement, delta: number, hasActive: boolean): boolean {
  const maxScroll = el.scrollHeight - el.clientHeight;
  if (maxScroll <= 1) return false;
  if (hasActive) return true;
  return delta > 0 ? el.scrollTop < maxScroll - 0.5 : el.scrollTop > 0.5;
}

function findScrollTarget(start: EventTarget | null, delta: number, active: Map<HTMLElement, ScrollAnim>): HTMLElement | null {
  let node = start instanceof HTMLElement ? start : start instanceof Node ? start.parentElement : null;
  while (node && node !== document.documentElement && node !== document.body) {
    if (node.hasAttribute('data-no-smooth-scroll')) return null;
    const tag = node.tagName;
    if (tag === 'TEXTAREA' || tag === 'SELECT') return null;

    const style = window.getComputedStyle(node);
    const oy = style.overflowY;
    if ((oy === 'auto' || oy === 'scroll' || oy === 'overlay') && style.scrollBehavior !== 'smooth') {
      if (canScrollInDirection(node, delta, active.has(node))) {
        return node;
      }
      // Respect overscroll-behavior-y: contain / none so inner panels don't chain out.
      if (style.overscrollBehaviorY === 'contain' || style.overscrollBehaviorY === 'none') {
        return null;
      }
    }
    node = node.parentElement;
  }
  return null;
}

/**
 * Installs global inertial mouse-wheel scrolling. Returns a cleanup function.
 */
export function installSmoothWheelScroll(): () => void {
  if (typeof window === 'undefined' || isMacLike()) return () => {};

  const active = new Map<HTMLElement, ScrollAnim>();
  let trackpadUntil = 0;
  // Rolling display frame interval (measured purely from rAF timestamps so the
  // first frame never mixes performance.now() with rAF's vsync clock).
  let frameDt = 1 / 120;
  let hoverOff = false;

  const setScrollingFlag = (on: boolean) => {
    if (on === hoverOff) return;
    hoverOff = on;
    if (on) document.documentElement.setAttribute('data-wheel-scrolling', '');
    else document.documentElement.removeAttribute('data-wheel-scrolling');
  };

  const syncFlag = () => {
    if (active.size === 0) setScrollingFlag(false);
  };

  const stopOne = (el: HTMLElement) => {
    const st = active.get(el);
    if (!st) return;
    if (st.raf) window.cancelAnimationFrame(st.raf);
    active.delete(el);
    syncFlag();
  };

  const stopAll = () => {
    active.forEach((st) => {
      if (st.raf) window.cancelAnimationFrame(st.raf);
    });
    active.clear();
    setScrollingFlag(false);
  };

  const tick = (el: HTMLElement, now: number) => {
    const st = active.get(el);
    if (!st) return;
    st.raf = 0;

    if (!el.isConnected || motionReduced()) {
      active.delete(el);
      syncFlag();
      return;
    }

    const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
    if (maxScroll <= 0) {
      active.delete(el);
      syncFlag();
      return;
    }

    // Abort immediately if the user grabbed the scrollbar or code jumped scrollTop.
    if (Math.abs(el.scrollTop - st.lastWritten) > 3) {
      active.delete(el);
      syncFlag();
      return;
    }

    let dt: number;
    if (st.lastTs === 0) {
      dt = frameDt;
    } else {
      const rawDt = (now - st.lastTs) / 1000;
      if (rawDt > 0.002 && rawDt < 0.035) {
        frameDt = frameDt * 0.75 + rawDt * 0.25;
      }
      dt = Math.min(Math.max(rawDt, 0.001), MAX_DT_SEC);
    }
    st.lastTs = now;
    st.target = Math.max(0, Math.min(maxScroll, st.target));

    const diff = st.target - st.current;
    if (Math.abs(diff) <= SETTLE_EPS) {
      el.scrollTop = st.target;
      active.delete(el);
      syncFlag();
      return;
    }

    const alpha = 1 - Math.exp(-dt * DAMPING);
    const step = diff * alpha;
    st.current += step;
    if (st.current < 0) st.current = 0;
    else if (st.current > maxScroll) st.current = maxScroll;

    el.scrollTop = st.current;
    st.lastWritten = el.scrollTop;

    setScrollingFlag(Math.abs(step) > 1.5);

    if (Math.abs(st.target - st.current) <= SETTLE_EPS) {
      el.scrollTop = st.target;
      active.delete(el);
      syncFlag();
      return;
    }

    st.raf = window.requestAnimationFrame((t) => tick(el, t));
  };

  const onWheel = (e: WheelEvent) => {
    if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
    if (motionReduced()) return;

    const now = performance.now();

    // Precision touchpads emit tiny continuous pixel deltas or simultaneous X/Y motion;
    // keep them 100% native so OS momentum is never double-smoothed.
    if (e.deltaMode === 0 && (Math.abs(e.deltaX) > 0 || (Math.abs(e.deltaY) > 0 && Math.abs(e.deltaY) < 15))) {
      trackpadUntil = now + TRACKPAD_COOLDOWN_MS;
      stopAll();
      return;
    }
    if (now < trackpadUntil && e.deltaMode === 0) {
      return;
    }
    if (e.deltaY === 0 || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return;

    const probeDelta = e.deltaY;
    const el = findScrollTarget(e.target, probeDelta, active);
    if (!el) return;

    const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
    if (maxScroll <= 0) return;

    const rawDelta = normalizeDeltaY(e, el.clientHeight);
    const delta = rawDelta * WHEEL_MULTIPLIER;

    // If already pinned at the boundary and scrolling further out, let native/chaining handle it.
    const existing = active.get(el);
    if (!existing && ((delta > 0 && el.scrollTop >= maxScroll - 0.5) || (delta < 0 && el.scrollTop <= 0.5))) {
      return;
    }

    e.preventDefault();

    let st = existing;
    if (!st || Math.abs(el.scrollTop - st.lastWritten) > 3) {
      if (st?.raf) window.cancelAnimationFrame(st.raf);
      st = {
        el,
        current: el.scrollTop,
        target: el.scrollTop,
        lastWritten: el.scrollTop,
        lastTs: 0,
        raf: 0,
      };
      active.set(el, st);
    }

    // Reversing direction mid-glide snaps target to current so direction change feels instant.
    const remaining = st.target - st.current;
    if (remaining !== 0 && Math.sign(delta) !== Math.sign(remaining)) {
      st.target = st.current;
    }

    // Cap runaway lead so free-spinning wheels stay responsive and stop promptly.
    const maxLead = Math.max(el.clientHeight * 2.2, 1500);
    const nextTarget = Math.max(0, Math.min(maxScroll, st.target + delta));
    const clampedLead = Math.max(st.current - maxLead, Math.min(st.current + maxLead, nextTarget));
    st.target = Math.max(0, Math.min(maxScroll, clampedLead));

    if (!st.raf) {
      st.lastTs = 0;
      st.raf = window.requestAnimationFrame((t) => tick(el, t));
    }
  };

  const onPointerDown = () => stopAll();
  const onTouchStart = () => stopAll();
  const onKeyDown = (e: KeyboardEvent) => {
    if (SCROLL_KEYS.has(e.key)) stopAll();
  };
  const onBlur = () => stopAll();
  const onResize = () => {
    // Clamp targets after layout changes instead of keeping stale bounds.
    active.forEach((st, el) => {
      const maxScroll = Math.max(0, el.scrollHeight - el.clientHeight);
      if (maxScroll <= 0) {
        stopOne(el);
      } else {
        st.target = Math.min(st.target, maxScroll);
      }
    });
  };

  window.addEventListener('wheel', onWheel, { passive: false });
  window.addEventListener('pointerdown', onPointerDown, { passive: true, capture: true });
  window.addEventListener('touchstart', onTouchStart, { passive: true, capture: true });
  window.addEventListener('keydown', onKeyDown, { passive: true, capture: true });
  window.addEventListener('blur', onBlur, { passive: true });
  window.addEventListener('resize', onResize, { passive: true });

  return () => {
    stopAll();
    window.removeEventListener('wheel', onWheel);
    window.removeEventListener('pointerdown', onPointerDown, { capture: true });
    window.removeEventListener('touchstart', onTouchStart, { capture: true });
    window.removeEventListener('keydown', onKeyDown, { capture: true });
    window.removeEventListener('blur', onBlur);
    window.removeEventListener('resize', onResize);
  };
}
