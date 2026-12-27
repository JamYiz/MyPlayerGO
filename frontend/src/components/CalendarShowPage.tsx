import React, { useMemo, useState } from 'react';
import { useApp } from '../context/AppStore';
import { getLocale, useT } from '../i18n';
import { useBack } from '../lib/back';
import { desktopBridge } from '../lib/bridge';
import { useCalendarShow } from '../lib/calendar';
import { clockOf, nextEpisode, sourceOf } from '../lib/calendarDays';
import { useLogo } from '../lib/logo';
import type { CalendarEpisode, CalendarItem, CalendarSource, MediaItem } from '../types/app';
import { Icon, Glyph } from './icons/Icon';
import { CopyName, Overview } from './ms/MSPages';
import { fmtRuntime, useImmersive } from './ms/msCore';
import { ServerLogo } from './ServerLogo';
import { useContextMenu } from './ui/ContextMenu';
import { IconButton } from './ui/Primitives';
import { StickyBack } from './ui/StickyBack';
import { Score } from '../views/CalendarView';

const PAD = 40;

/**
 * 日历 › a show: its picture, story and episodes, and one place to play it
 * from. Several places are one show: the one used last is chosen, another is a
 * click away, and an episode the chosen one lacks plays from one that has it.
 */
export const CalendarShowPage: React.FC<{ item: CalendarItem; onBack: () => void }> = ({ item, onBack }) => {
  const t = useT();
  useImmersive();
  useBack(onBack);
  const { playItem } = useApp();
  const menu = useContextMenu();
  const { show, error } = useCalendarShow(item);
  const [picked, setPicked] = useState('');
  const [loaded, setLoaded] = useState('');
  const art = show?.art;
  const [logo, logoFailed] = useLogo(art?.logoUrl);
  const sources = useMemo(() => show?.sources ?? [], [show]);
  const source = sources.find((s) => s.key === picked) ?? sources[0];
  const eps = useMemo(() => show?.episodes ?? [], [show]);
  const next = useMemo(() => nextEpisode(eps, sources), [eps, sources]);
  const original = item.original && item.original !== item.title ? item.original : '';
  const weekday = new Date(2024, 0, item.weekday).toLocaleDateString(getLocale(), { weekday: 'long' });
  const day = getLocale() === 'en-US' ? `${weekday}s` : weekday.replace('星期', '周');
  const poster = show?.posterUrl || item.coverUrl;
  const web = (url?: string) => url && void desktopBridge.openExternal(url).catch(() => {});
  const play = (ep: CalendarEpisode) => {
    const s = sourceOf(sources, ep.ep, source?.key ?? '');
    if (s) playItem(startAt(s.episodes[ep.ep], ep));
  };

  return (
    <div className="ms-detail detail-page anim-fade relative min-h-full">
      <StickyBack onBack={onBack} pad={PAD} />
      <div className="ms-backdrop" aria-hidden="true">
        {art?.backdropUrl ? (
          <img src={art.backdropUrl} alt="" draggable={false} onLoad={() => setLoaded(art.backdropUrl!)} className="detail-backdrop" data-loaded={loaded === art.backdropUrl || undefined} />
        ) : poster ? (
          <img src={poster} alt="" draggable={false} className="ms-backdrop-poster" />
        ) : null}
        <div className="ms-backdrop-scrim" />
      </div>

      <div className="relative z-[1] flex flex-col" style={{ minHeight: 'min(66vh, 680px)', padding: `8px ${PAD}px 30px` }}>
        <div className="h-10" />
        <div className="flex-1" />
        <div className="max-w-[720px]">
          {logo ? (
            <img src={logo} onError={logoFailed} alt={item.title} draggable={false} className="detail-logo mb-3 max-h-[130px] max-w-[min(460px,80%)] object-contain object-left" />
          ) : (
            <h1 className="detail-title mb-2 text-[44px] leading-[1.08] font-semibold tracking-[-0.02em] text-white">
              <CopyName text={item.title} />
            </h1>
          )}
          <div className="ms-names t-base mb-3.5 font-medium text-white/80">
            {logo && <CopyName text={item.title} />}
            {original && <CopyName text={original} label={t('detail.copyOriginal')} className="text-white/55" />}
          </div>
          <div className="t-base t-num flex flex-wrap items-center gap-x-4 gap-y-1 font-medium text-white/80">
            <Score item={item} size={15} />
            <span>{item.at > 0 ? t('calendar.airs', { day, time: clockOf(item.at) }) : t('calendar.airsDay', { day })}</span>
            {item.eps > 0 && <span>{t('calendar.epsTotal', { n: item.eps })}</span>}
            {art && art.genres.length > 0 && <span>{art.genres.slice(0, 4).join(t('common.listSep'))}</span>}
          </div>
          <div className="mt-6 flex flex-wrap items-center gap-2.5">
            {next ? (
              <button type="button" className="resume-pill" onClick={() => play(next)} data-kubai-trigger>
                {!next.seen && next.progress > 0.02 && <span className="resume-fill" style={{ transform: `scaleX(${next.progress})` }} />}
                <span className="relative flex items-center gap-2">
                  <Icon name="play" size={17} still />
                  {!next.seen && next.progress > 0.02 ? t('calendar.goOn', { n: next.ep }) : t('calendar.play', { n: next.ep })}
                </span>
              </button>
            ) : (
              show &&
              !show.looking && (
                <button type="button" className="resume-pill" onClick={() => web(show.bangumiUrl)} data-kubai-trigger>
                  <span className="relative flex items-center gap-2">
                    <Icon name="external-link" size={16} still />
                    {t('calendar.onBangumi')}
                  </span>
                </button>
              )
            )}
            {source && (
              <button
                type="button"
                className="version-pill"
                disabled={sources.length < 2}
                data-tip={sources.length > 1 ? t('calendar.source') : undefined}
                onClick={(e) =>
                  menu.openAt(e.currentTarget, () =>
                    sources.map((s) => ({ label: nameOf(s, t('calendar.local')), checked: s.key === source.key, kbd: t('calendar.sourceEps', { n: Object.keys(s.episodes).length }), onSelect: () => setPicked(s.key) })),
                  )
                }
              >
                <ServerLogo protocol={source.protocol} size={18} />
                <span className="truncate">{nameOf(source, t('calendar.local'))}</span>
                {sources.length > 1 && <Glyph name="chevron-down" size={14} />}
              </button>
            )}
            {show?.looking && (
              <span className="t-sm anim-fade flex items-center gap-2 px-1 text-white/60">
                <Icon name="loader" size={15} className="animate-spin" still />
                {t('calendar.looking')}
              </span>
            )}
            {show && !show.looking && !next && <span className="t-sm anim-fade order-last px-1 text-white/60">{t('calendar.none')}</span>}
            {next && <IconButton icon="external-link" label={t('calendar.onBangumi')} size="lg" className="detail-glass" onClick={() => web(show?.bangumiUrl)} />}
            {show?.tmdbUrl && <IconButton icon="film" label={t('calendar.onTmdb')} size="lg" className="detail-glass" onClick={() => web(show.tmdbUrl)} />}
          </div>
        </div>
      </div>

      <div className="relative z-[1] space-y-11" style={{ padding: `0 ${PAD}px 96px` }}>
        {error && !show && (
          <div className="t-base" style={{ color: 'var(--ink-3)' }}>
            {error}
          </div>
        )}
        {art?.overview && (
          <div className="min-w-0 max-w-[880px]">
            <Overview text={art.overview} />
          </div>
        )}
        <section>
          <h2 className="t-lg mb-3.5 flex items-baseline gap-2.5 font-semibold">
            {t('calendar.episodes')}
            {eps.some((e) => e.seen) && (
              <span className="t-xs t-num font-normal" style={{ color: 'var(--ink-3)' }}>
                {t('detail.series.watchedOf', { done: eps.filter((e) => e.seen).length, total: eps.length })}
              </span>
            )}
          </h2>
          <div className="space-y-1.5">
            {!show && !error
              ? Array.from({ length: 4 }).map((_, i) => <div key={i} className="skeleton h-[118px] rounded-[16px]" />)
              : eps.map((ep, i) => {
                  const s = sourceOf(sources, ep.ep, source?.key ?? '');
                  return <EpisodeRow key={ep.ep} ep={ep} index={i} art={art?.backdropUrl} lacks={!s && sources.length > 0} from={s && s !== source ? nameOf(s, t('calendar.local')) : ''} onPlay={s ? () => play(ep) : undefined} />;
                })}
          </div>
        </section>
        {show && show.cast.length > 0 && (
          <section>
            <h2 className="t-lg mb-3.5 font-semibold">{t('detail.castAndCrew')}</h2>
            <div className="flex gap-4 overflow-x-auto pb-2" style={{ scrollbarWidth: 'none' }}>
              {show.cast.map((p, i) => (
                <div key={`${p.name}-${i}`} className="anim-item w-[100px] shrink-0 text-center" style={{ '--i': Math.min(i, 14) } as React.CSSProperties}>
                  <div className="mx-auto h-[88px] w-[88px] overflow-hidden rounded-full" style={{ background: 'var(--bg-sunken)', boxShadow: 'inset 0 0 0 0.5px var(--line)' }}>
                    {p.imageUrl ? (
                      <img src={p.imageUrl} alt="" loading="lazy" draggable={false} className="h-full w-full object-cover" style={{ objectPosition: 'center top' }} />
                    ) : (
                      <span className="flex h-full w-full items-center justify-center text-[22px] font-semibold" style={{ color: 'var(--ink-3)' }}>
                        {p.name.slice(0, 1)}
                      </span>
                    )}
                  </div>
                  <div className="t-xs mt-2 truncate font-medium" title={p.name}>
                    {p.name}
                  </div>
                  <div className="t-xs truncate" style={{ color: 'var(--ink-3)' }} title={p.role}>
                    {p.role}
                  </div>
                </div>
              ))}
            </div>
          </section>
        )}
      </div>
    </div>
  );
};

const nameOf = (s: CalendarSource, local: string) => (s.kind === 'local' ? local : s.name);

/** The place goes with the episode, not with the file: another source goes on
 * where the last one stopped. */
function startAt(item: MediaItem, ep: CalendarEpisode): MediaItem {
  return ep.seen || ep.progress <= (item.progress || 0) ? item : { ...item, progress: ep.progress };
}

const EpisodeRow: React.FC<{ ep: CalendarEpisode; index: number; art?: string; from: string; /** Others can be played, this one not. */ lacks: boolean; onPlay?: () => void }> = ({ ep, index, art, from, lacks, onPlay }) => {
  const t = useT();
  const [bad, setBad] = useState(false);
  const img = !bad && ep.stillUrl ? ep.stillUrl : '';
  const day = ep.air ? new Date(`${ep.air}T12:00:00`) : null;
  const future = Boolean(day && day.getTime() - 12 * 3600_000 > Date.now());
  const said = day ? day.toLocaleDateString(getLocale(), { month: 'long', day: 'numeric' }) : '';
  return (
    <div
      role={onPlay ? 'button' : undefined}
      tabIndex={onPlay ? 0 : undefined}
      onClick={onPlay}
      onKeyDown={(e) => e.key === 'Enter' && onPlay?.()}
      className="cal-ep episode-row anim-item group flex gap-4 rounded-[16px] p-2.5"
      data-none={lacks || undefined}
      style={{ '--i': Math.min(index, 12) } as React.CSSProperties}
    >
      <div className="cal-still relative aspect-video w-[200px] shrink-0 overflow-hidden rounded-[12px]" style={{ background: 'var(--bg-sunken)' }}>
        {img ? (
          <img src={img} alt="" draggable={false} loading="lazy" onError={() => setBad(true)} className="h-full w-full object-cover" />
        ) : art ? (
          <img src={art} alt="" draggable={false} loading="lazy" className="h-full w-full object-cover opacity-40" />
        ) : null}
        {onPlay && (
          <div className="pointer-events-none absolute inset-0 flex items-center justify-center opacity-0 transition-opacity group-hover:opacity-100" style={{ background: 'rgba(0,0,0,0.25)' }}>
            <span className="flex h-10 w-10 items-center justify-center rounded-full" style={{ background: 'var(--accent)', color: 'var(--accent-fg)' }}>
              <Icon name="play" size={18} still />
            </span>
          </div>
        )}
        {!ep.seen && ep.progress > 0.02 && (
          <div className="absolute inset-x-2 bottom-2 h-[3px] overflow-hidden rounded-full bg-white/30">
            <div className="h-full rounded-full bg-white" style={{ width: `${Math.min(100, ep.progress * 100)}%` }} />
          </div>
        )}
      </div>
      <div className="min-w-0 flex-1 py-1">
        <div className="flex items-center gap-2">
          <span className="t-base truncate font-semibold" style={lacks ? { color: 'var(--ink-3)' } : undefined}>
            {ep.ep}. {ep.title || t('calendar.epN', { n: ep.ep })}
          </span>
          {ep.seen && (
            <span className="shrink-0" style={{ color: 'var(--ok)' }} data-tip={t('detail.series.watched')}>
              <Glyph name="check" size={14} strokeWidth={2.6} />
            </span>
          )}
        </div>
        <div className="t-xs t-num mt-0.5 flex gap-3" style={{ color: 'var(--ink-3)' }}>
          {said && <span>{future ? t('calendar.willAir', { date: said }) : said}</span>}
          {(ep.runtimeMin ?? 0) > 0 && <span>{fmtRuntime(ep.runtimeMin! * 60)}</span>}
          {from && <span>{t('calendar.via', { name: from })}</span>}
          {lacks && !future && <span>{t('calendar.none')}</span>}
        </div>
        {ep.overview && (
          <p className="t-xs mt-1.5 line-clamp-2 leading-[1.6]" style={{ color: 'var(--ink-2)' }}>
            {ep.overview}
          </p>
        )}
      </div>
    </div>
  );
};
