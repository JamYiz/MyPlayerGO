import React, { useEffect, useRef, useState } from 'react';
import { getLocale, isChinese, useT } from '../../i18n';
import { IconButton } from '../ui/Primitives';
import { Popover } from '../ui/Overlay';
import { SmoothHeight } from '../ui/SmoothHeight';
import { dateText, monthDays, moveTime, timeText, withDate, withTime, type Times } from './timeEdit';

/** A field that is kept once it is left, Enter pressed, or stepped with the
 * arrow keys; what can't be read goes back to what it was. */
const Typed: React.FC<{ value: string; label: string; className?: string; onType: (text: string) => boolean; onStep: (n: 1 | -1) => void }> = ({ value, label, className, onType, onStep }) => {
  const [text, setText] = useState(value);
  useEffect(() => setText(value), [value]);
  const keep = () => {
    if (text !== value && !onType(text)) setText(value);
  };
  return (
    <input
      value={text}
      aria-label={label}
      inputMode="numeric"
      spellCheck={false}
      autoComplete="off"
      maxLength={10}
      className={`t-num ${className ?? ''}`}
      onChange={(e) => setText(e.target.value)}
      onBlur={keep}
      onKeyDown={(e) => {
        if (e.key === 'Enter') keep();
        if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
        e.preventDefault();
        onStep(e.key === 'ArrowUp' ? 1 : -1);
      }}
    />
  );
};

const Calendar: React.FC<{ at: number; onPick: (d: Date) => void }> = ({ at, onPick }) => {
  const tr = useT();
  const [shown, setShown] = useState(() => new Date(new Date(at).getFullYear(), new Date(at).getMonth(), 1));
  const first = isChinese() ? 1 : 0;
  const days = monthDays(shown.getFullYear(), shown.getMonth(), first);
  const go = (n: number) => setShown((d) => new Date(d.getFullYear(), d.getMonth() + n, 1));
  const weekday = new Intl.DateTimeFormat(getLocale(), { weekday: 'narrow' });
  const on = dateText(at);
  const today = dateText(Date.now());
  return (
    <div data-tk-cal className="p-1.5">
      <div className="mb-1.5 flex items-center justify-between">
        <IconButton glyph="chevron-left" label={tr('common.previous')} size="sm" onClick={() => go(-1)} />
        <span className="t-base t-num font-semibold">{shown.toLocaleDateString(getLocale(), { year: 'numeric', month: 'long' })}</span>
        <IconButton glyph="chevron-right" label={tr('common.next')} size="sm" onClick={() => go(1)} />
      </div>
      <div className="tk-cal" aria-hidden>
        {days.slice(0, 7).map((d) => (
          <span key={d.getDay()} className="t-xs grid h-7 place-items-center" style={{ color: 'var(--ink-3)' }}>
            {weekday.format(d)}
          </span>
        ))}
      </div>
      <SmoothHeight>
        <div key={shown.getTime()} className="tk-cal anim-fade">
          {days.map((d) => {
            const k = dateText(d.getTime());
            return (
              <button
                key={k}
                type="button"
                className="tk-day t-num"
                data-on={k === on || undefined}
                data-today={k === today || undefined}
                data-out={d.getMonth() !== shown.getMonth() || undefined}
                aria-label={d.toLocaleDateString(getLocale(), { year: 'numeric', month: 'long', day: 'numeric' })}
                onClick={() => onPick(d)}
              >
                {d.getDate()}
              </button>
            );
          })}
        </div>
      </SmoothHeight>
    </div>
  );
};

const TimeRow: React.FC<{ label: string; at: number; invalid: boolean; onChange: (ms: number) => void }> = ({ label, at, invalid, onChange }) => {
  const tr = useT();
  const field = useRef<HTMLSpanElement | null>(null);
  const [open, setOpen] = useState(false);
  const take = (ms: number | null) => {
    if (ms === null) return false;
    onChange(ms);
    return true;
  };
  const day = (n: number) => {
    const d = new Date(at);
    return new Date(d.getFullYear(), d.getMonth(), d.getDate() + n, d.getHours(), d.getMinutes()).getTime();
  };
  return (
    <>
      <span className="t-xs font-medium" style={{ color: 'var(--ink-2)' }}>
        {label}
      </span>
      <span ref={field} className="field tk-time" data-invalid={invalid ? 'true' : undefined}>
        <Typed value={dateText(at)} label={`${label} ${tr('ticket.sheet.date')}`} onType={(s) => take(withDate(at, s))} onStep={(n) => onChange(day(n))} />
        <IconButton icon="calendar" label={tr('ticket.sheet.date')} size="xs" on={open} onClick={() => setOpen((v) => !v)} />
        <Typed value={timeText(at)} label={`${label} ${tr('ticket.sheet.time')}`} className="tk-clock" onType={(s) => take(withTime(at, s))} onStep={(n) => onChange(at + n * 60_000)} />
      </span>
      <Popover open={open} onClose={() => setOpen(false)} anchor={field.current} width={260} align="start">
        <Calendar
          at={at}
          onPick={(d) => {
            const old = new Date(at);
            onChange(new Date(d.getFullYear(), d.getMonth(), d.getDate(), old.getHours(), old.getMinutes()).getTime());
            setOpen(false);
          }}
        />
      </Popover>
    </>
  );
};

/** 开场 and 散场 of a pass. onChange has times that fit only; onValid says
 * whether those shown do. */
export const TicketTimes: React.FC<{ start: number; end: number; onChange: (t: Times) => void; onValid: (ok: boolean) => void }> = ({ start, end, onChange, onValid }) => {
  const tr = useT();
  const [times, setTimes] = useState<Times>({ start, end });
  const bad = times.end < times.start;
  const move = (which: keyof Times, at: number) => {
    const next = moveTime(times, which, at);
    setTimes(next);
    onValid(next.end >= next.start);
    if (next.end >= next.start) onChange(next);
  };
  return (
    <div className="mt-4">
      <div className="tk-times">
        <TimeRow label={tr('ticket.start')} at={times.start} invalid={false} onChange={(at) => move('start', at)} />
        <TimeRow label={tr('ticket.end')} at={times.end} invalid={bad} onChange={(at) => move('end', at)} />
      </div>
      <SmoothHeight>
        {bad ? (
          <div className="t-xs anim-fade pt-1.5" style={{ color: 'var(--err)' }} role="alert">
            {tr('ticket.sheet.endFirst')}
          </div>
        ) : null}
      </SmoothHeight>
    </div>
  );
};
