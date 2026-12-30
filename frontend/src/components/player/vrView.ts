import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { desktopBridge } from '../../lib/bridge';
import type { VrEye, VrGeometry, VrMode, VrStereo } from '../../types/app';
import type { PlayerController } from './usePlayer';
import { t, type TranslateFn } from '../../i18n';

export const DEFAULT_VR_FOV = 100;
export const VR_MIN_FOV = 20;
export const VR_MAX_FOV = 165;
export const VR_WHEEL_FOV_STEP = 4;

export const EMPTY_VR_MODE: VrMode = {
  enabled: false,
  geometry: 'flat',
  stereo: 'sbs',
  eye: 'left',
  fov: DEFAULT_VR_FOV,
  fisheyeFov: 180,
  sampling: 'linear',
};

export interface VrPreset {
  enabled: boolean;
  geometry: VrGeometry;
  stereo: VrStereo;
  eye: VrEye;
}

/** Six quick-cycle presets matching flat-screen VR conventions. */
export const VR_PRESETS: readonly VrPreset[] = [
  { enabled: false, geometry: 'flat', stereo: 'sbs', eye: 'left' },
  { enabled: true, geometry: '180', stereo: 'sbs', eye: 'left' },
  { enabled: true, geometry: '180', stereo: 'sbs', eye: 'right' },
  { enabled: true, geometry: 'fisheye', stereo: 'sbs', eye: 'left' },
  { enabled: true, geometry: '360', stereo: 'mono', eye: 'left' },
  { enabled: true, geometry: '360', stereo: 'tb', eye: 'left' },
];

export function vrSupportedStereos(g: VrGeometry): VrStereo[] {
  switch (g) {
    case '180':
    case 'fisheye':
    case 'eac':
      return ['mono', 'sbs'];
    case '360':
      return ['mono', 'sbs', 'tb'];
    case 'cylindrical':
      return ['mono'];
    default:
      return ['mono'];
  }
}

export function vrIsStereo(vr: VrMode): boolean {
  return vr.enabled && vr.stereo !== 'mono';
}

export function vrBadge(vr?: VrMode): string {
  if (!vr?.enabled) return 'VR';
  switch (vr.geometry) {
    case '180':
      return '180°';
    case '360':
      return '360°';
    case 'fisheye':
      return 'FE';
    case 'cylindrical':
      return 'CYL';
    case 'eac':
      return 'EAC';
    default:
      return 'VR';
  }
}

export function vrSummary(vr: VrMode | undefined, tr: TranslateFn = t): string {
  if (!vr?.enabled) return tr('player.vr.off');
  const geom =
    vr.geometry === '180'
      ? '180°'
      : vr.geometry === '360'
        ? '360°'
        : vr.geometry === 'fisheye'
          ? `${tr('player.vr.geomFisheye')} ${Math.round(vr.fisheyeFov || 180)}°`
          : vr.geometry === 'cylindrical'
            ? tr('player.vr.geomCylindrical')
            : vr.geometry === 'eac'
              ? 'EAC'
              : 'VR';
  if (vr.stereo === 'mono') return `${geom} · 2D`;
  const stereo = vr.stereo === 'tb' ? '3D TB' : '3D SBS';
  const eye = vr.eye === 'right' ? tr('player.vr.eyeRight') : vr.eye === 'both' ? tr('player.vr.eyeBoth') : tr('player.vr.eyeLeft');
  return `${geom} · ${stereo} · ${eye}`;
}

export function nextVrPreset(cur: VrMode | undefined, defaultFov = DEFAULT_VR_FOV): VrMode {
  const base: VrMode = { ...EMPTY_VR_MODE, fov: defaultFov, ...cur };
  let idx = 0;
  if (base.enabled) {
    idx = VR_PRESETS.findIndex((p, i) => i > 0 && p.geometry === base.geometry && p.stereo === base.stereo && (p.stereo === 'mono' || p.eye === base.eye));
    if (idx < 0) idx = VR_PRESETS.length - 1;
  }
  const next = VR_PRESETS[(idx + 1) % VR_PRESETS.length];
  return {
    ...base,
    enabled: next.enabled,
    geometry: next.geometry,
    stereo: next.stereo,
    eye: next.eye,
  };
}

const PITCH_LIMIT = (85 * Math.PI) / 180;
const BASE_DRAG_SENS = 0.0052;
const BASE_LOOK_SENS = 0.0036;

function normalizeYaw(a: number): number {
  let v = a;
  while (v > Math.PI) v -= 2 * Math.PI;
  while (v < -Math.PI) v += 2 * Math.PI;
  return v;
}

function clampPitch(a: number): number {
  return Math.max(-PITCH_LIMIT, Math.min(PITCH_LIMIT, a));
}

function clampFov(f: number): number {
  return Math.max(VR_MIN_FOV, Math.min(VR_MAX_FOV, f));
}

export interface VrViewController {
  /** True while free-look mode (Pointer Lock or fallback) is active. */
  freeLook: boolean;
  /** Timestamp (performance.now()) when free-look last ended, so Esc won't also exit fullscreen. */
  freeLookExitedAt: () => number;
  /** Applies a drag delta in CSS pixels (press-and-drag). */
  drag: (dx: number, dy: number) => void;
  /** Adjusts FOV by deltaDeg and returns the rounded new FOV. */
  zoomFov: (deltaDeg: number) => number;
  /** Enters or exits free-look mode, locking pointer to target when supported. */
  toggleFreeLook: (target?: HTMLElement | null) => boolean;
  exitFreeLook: () => void;
  /** Recenters yaw/pitch/roll and resets FOV to default. */
  reset: () => void;
}

/**
 * Interactive VR camera controller for PlayerChrome (both windowed and
 * full-screen overlay surfaces). Batches high-frequency mouse drags and
 * Pointer Lock movements to one RPC per animation frame.
 */
export function useVrView(ctl: PlayerController, active: boolean, onFreeLookChange?: (on: boolean) => void): VrViewController {
  const vr = ctl.snap.vr ?? EMPTY_VR_MODE;
  const enabled = active && Boolean(vr.enabled);
  const invert = Boolean(ctl.prefs.vrInvertMouse);
  const defaultFov = ctl.prefs.vrDefaultFov || DEFAULT_VR_FOV;

  const cam = useRef({ yaw: 0, pitch: 0, roll: 0, fov: vr.fov || defaultFov });
  const raf = useRef(0);
  const dirty = useRef(false);
  const [freeLook, setFreeLook] = useState(false);
  const freeLookRef = useRef(false);
  const freeLookExitedAtRef = useRef(0);
  const fallbackPos = useRef<{ x: number; y: number } | null>(null);
  const lockedEl = useRef<HTMLElement | null>(null);

  const ctlRef = useRef(ctl);
  ctlRef.current = ctl;
  const invertRef = useRef(invert);
  invertRef.current = invert;
  const defaultFovRef = useRef(defaultFov);
  defaultFovRef.current = defaultFov;
  const onFreeLookRef = useRef(onFreeLookChange);
  onFreeLookRef.current = onFreeLookChange;

  const flush = useCallback(() => {
    raf.current = 0;
    if (!dirty.current) return;
    dirty.current = false;
    ctlRef.current.setVrCamera({ ...cam.current });
  }, []);

  const schedule = useCallback(() => {
    dirty.current = true;
    if (!raf.current) {
      raf.current = window.requestAnimationFrame(flush);
    }
  }, [flush]);

  const setFreeLookState = useCallback((on: boolean) => {
    if (freeLookRef.current === on) return;
    freeLookRef.current = on;
    if (!on) {
      freeLookExitedAtRef.current = performance.now();
      fallbackPos.current = null;
      lockedEl.current = null;
    }
    setFreeLook(on);
    onFreeLookRef.current?.(on);
  }, []);

  const exitFreeLook = useCallback(() => {
    if (document.pointerLockElement) {
      try {
        document.exitPointerLock();
      } catch {
        /* ignore */
      }
    }
    setFreeLookState(false);
  }, [setFreeLookState]);

  // Sync camera from Go whenever VR activates, switches file, or moves between
  // windowed and fullscreen surfaces so orientation never jumps back to zero.
  useEffect(() => {
    if (!enabled) {
      exitFreeLook();
      return;
    }
    if (ctlRef.current.kind !== 'mpv') {
      cam.current.fov = vr.fov || defaultFovRef.current;
      return;
    }
    let alive = true;
    void desktopBridge
      .mpvGetVrCamera()
      .then((c) => {
        if (!alive || !c) return;
        cam.current = {
          yaw: c.yaw || 0,
          pitch: c.pitch || 0,
          roll: c.roll || 0,
          fov: c.fov > 0 ? c.fov : vr.fov || defaultFovRef.current,
        };
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [enabled, ctl.snap.path, vr.geometry, vr.stereo, exitFreeLook]);

  // Keep local FOV aligned when changed from the VR card slider.
  useEffect(() => {
    if (vr.fov > 0 && Math.abs(cam.current.fov - vr.fov) > 0.5) {
      cam.current.fov = vr.fov;
    }
  }, [vr.fov]);

  // Cancel any pending rAF on unmount.
  useEffect(
    () => () => {
      if (raf.current) window.cancelAnimationFrame(raf.current);
      raf.current = 0;
    },
    [],
  );

  // Free-look pointer movement (Pointer Lock movementX/Y + non-locked fallback).
  useEffect(() => {
    if (!freeLook || !enabled) return;
    const onLockChange = () => {
      if (lockedEl.current && document.pointerLockElement !== lockedEl.current) {
        setFreeLookState(false);
      }
    };
    const onMove = (e: MouseEvent) => {
      if (!freeLookRef.current) return;
      let dx = 0;
      let dy = 0;
      if (document.pointerLockElement) {
        dx = e.movementX;
        dy = e.movementY;
      } else {
        if (fallbackPos.current) {
          dx = e.clientX - fallbackPos.current.x;
          dy = e.clientY - fallbackPos.current.y;
        }
        fallbackPos.current = { x: e.clientX, y: e.clientY };
      }
      if (dx === 0 && dy === 0) return;
      const sign = invertRef.current ? -1 : 1;
      const sens = BASE_LOOK_SENS * (cam.current.fov / DEFAULT_VR_FOV);
      cam.current.yaw = normalizeYaw(cam.current.yaw + dx * sens * sign);
      cam.current.pitch = clampPitch(cam.current.pitch - dy * sens * sign);
      schedule();
    };
    const onBlur = () => exitFreeLook();
    document.addEventListener('pointerlockchange', onLockChange);
    window.addEventListener('mousemove', onMove);
    window.addEventListener('blur', onBlur);
    return () => {
      document.removeEventListener('pointerlockchange', onLockChange);
      window.removeEventListener('mousemove', onMove);
      window.removeEventListener('blur', onBlur);
    };
  }, [freeLook, enabled, schedule, setFreeLookState, exitFreeLook]);

  const drag = useCallback(
    (dx: number, dy: number) => {
      if (!enabled || (dx === 0 && dy === 0)) return;
      const sign = invertRef.current ? -1 : 1;
      const sens = BASE_DRAG_SENS * (cam.current.fov / DEFAULT_VR_FOV);
      cam.current.yaw = normalizeYaw(cam.current.yaw - dx * sens * sign);
      cam.current.pitch = clampPitch(cam.current.pitch + dy * sens * sign);
      schedule();
    },
    [enabled, schedule],
  );

  const zoomFov = useCallback(
    (deltaDeg: number): number => {
      const next = clampFov(cam.current.fov + deltaDeg);
      cam.current.fov = next;
      schedule();
      return Math.round(next);
    },
    [schedule],
  );

  const toggleFreeLook = useCallback(
    (target?: HTMLElement | null): boolean => {
      if (!enabled) return false;
      if (freeLookRef.current) {
        exitFreeLook();
        return false;
      }
      fallbackPos.current = null;
      const el = target ?? document.body;
      if (typeof el?.requestPointerLock === 'function') {
        lockedEl.current = el;
        try {
          const res = el.requestPointerLock() as unknown as Promise<void> | undefined;
          if (res && typeof res.catch === 'function') {
            void res.catch(() => {
              // Pointer Lock denied in this WebView: stay in fallback free-look.
              lockedEl.current = null;
            });
          }
        } catch {
          lockedEl.current = null;
        }
      }
      setFreeLookState(true);
      return true;
    },
    [enabled, exitFreeLook, setFreeLookState],
  );

  const reset = useCallback(() => {
    cam.current = { yaw: 0, pitch: 0, roll: 0, fov: defaultFovRef.current };
    dirty.current = false;
    ctlRef.current.resetVrCamera();
  }, []);

  return useMemo(
    () => ({
      freeLook,
      freeLookExitedAt: () => freeLookExitedAtRef.current,
      drag,
      zoomFov,
      toggleFreeLook,
      exitFreeLook,
      reset,
    }),
    [freeLook, drag, zoomFov, toggleFreeLook, exitFreeLook, reset],
  );
}
