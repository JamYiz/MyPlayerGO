/**
 * Pure VR input / Escape / fullscreen transition guards shared by vrChrome
 * and unit-tested directly under Node (src/lib/test/ui.test.ts).
 */

export const VR_ESCAPE_GRACE_MS = 180;

export interface VrInputSnap {
  vrExtOn?: boolean;
  vrEnabled?: boolean;
  audio?: boolean;
  image?: boolean;
  discMenuActive?: boolean;
}

/** Whether VR mode-level shortcuts (panel, cycle, toggle) may run on this file. */
export function vrActionAllowed(s: VrInputSnap): boolean {
  return s.vrExtOn !== false && !s.audio && !s.image && !s.discMenuActive;
}

/** Whether live VR camera interactions (drag, wheel, middle-click, reset, free-look) are active. */
export function vrInteractive(s: VrInputSnap): boolean {
  return Boolean(s.vrEnabled) && !s.audio && !s.image;
}

/** Whether an unbound mouse button spec should be intercepted by VR free-look. */
export function vrWantsMouseSpec(spec: string, s: VrInputSnap): boolean {
  return spec === 'MouseMiddle' && vrInteractive(s);
}

/** Whether a primary pointer-down on the video surface should be intercepted by VR. */
export function vrWantsPointerDown(button: number, s: VrInputSnap): boolean {
  return button === 0 && vrInteractive(s);
}

/** Whether an unbound wheel event should adjust VR FOV or horizon roll. */
export function vrWantsWheel(s: VrInputSnap): boolean {
  return vrInteractive(s);
}

/**
 * Decides how Escape behaves around VR free-look:
 * - 'exit-freelook': free-look is active; exit it without leaving fullscreen.
 * - 'swallow': Pointer Lock just exited within VR_ESCAPE_GRACE_MS; keep fullscreen intact.
 * - 'passthrough': let PlayerChrome handle Escape (close card / exit fullscreen).
 */
export function vrEscapeAction(freeLook: boolean, exitedAt: number, now: number): 'exit-freelook' | 'swallow' | 'passthrough' {
  if (freeLook) return 'exit-freelook';
  if (exitedAt > 0 && now - exitedAt < VR_ESCAPE_GRACE_MS) return 'swallow';
  return 'passthrough';
}

/** Exiting or entering fullscreen must leave VR free-look and release Pointer Lock. */
export function vrFreeLookShouldExitOnFullscreen(prevFullscreen: boolean, nextFullscreen: boolean, freeLook: boolean): boolean {
  return prevFullscreen !== nextFullscreen && freeLook;
}
