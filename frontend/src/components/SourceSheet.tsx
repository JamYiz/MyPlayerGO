import React, { useEffect, useRef, useState } from 'react';
import { Button, PasswordField, TextField } from './ui/Primitives';
import { Sheet } from './ui/Overlay';
import { useApp } from '../context/AppStore';
import { desktopBridge, errorMessage } from '../lib/bridge';
import { resetMetaMisses } from '../lib/meta';
import { t, useT } from '../i18n';
import type { ScrapeSource } from '../types/app';

/** A source error in words: "无法连接 Bangumi：连接超时" instead of Go's text. */
export function friendlyScrapeError(e: string): string {
  const src = /(TMDB|Bangumi|TVmaze|iTunes|Apple TV)/i.exec(e)?.[1];
  const what = /deadline exceeded|timeout/i.test(e)
    ? t('settings.scrape.errTimeout')
    : /no such host|dial tcp|connection refused|unreachable|reset/i.test(e)
      ? t('settings.scrape.errConnect')
      : /429|too many/i.test(e)
        ? t('settings.scrape.errRateLimit')
        : /401|403|invalid api key/i.test(e)
          ? t('settings.scrape.errBadKey')
          : '';
  if (!what) return e;
  return src ? `${src} ${what}` : what;
}

/** What a source is called: its name, or its address's host. */
export function sourceTitle(s: ScrapeSource): string {
  return s.name || s.url.replace(/^https?:\/\//, '').split('/')[0];
}

type Said = { ok: boolean; text: string };

/** 自定义刮削源: the address of a server of the user's own, checked before it
 * is kept. source: the one to edit, null for a new one. */
export const SourceSheet: React.FC<{ open: boolean; source: ScrapeSource | null; onClose: () => void }> = ({ open, source, onClose }) => {
  const tr = useT();
  const { settings, updateSettings, isDesktop, showToast } = useApp();
  const [url, setUrl] = useState('');
  const [token, setToken] = useState('');
  const [name, setName] = useState('');
  const [busy, setBusy] = useState<'' | 'test' | 'save' | 'remove'>('');
  const [said, setSaid] = useState<Said | null>(null);
  const [sure, setSure] = useState(false);
  const turn = useRef(0);
  useEffect(() => {
    if (!open) return;
    turn.current++;
    setUrl(source?.url ?? '');
    setToken(source ? settings.scrapeTokens?.[source.url] ?? '' : '');
    setName(source?.name ?? '');
    setSaid(null);
    setBusy('');
    setSure(false);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);
  useEffect(() => {
    if (!sure) return;
    const id = window.setTimeout(() => setSure(false), 2600);
    return () => window.clearTimeout(id);
  }, [sure]);

  const fail = (e: unknown) => setSaid({ ok: false, text: friendlyScrapeError(errorMessage(e)) });
  const test = async () => {
    const my = ++turn.current;
    setBusy('test');
    setSaid(null);
    try {
      const r = isDesktop ? await desktopBridge.metaSourceTest(url, token) : { url, kind: 'metatube' as const, name: 'MetaTube' };
      if (my === turn.current) setSaid({ ok: true, text: tr('settings.sources.works', { name: r.name || tr('settings.sources.open') }) });
    } catch (e) {
      if (my === turn.current) fail(e);
    } finally {
      if (my === turn.current) setBusy('');
    }
  };
  const save = async () => {
    const my = ++turn.current;
    setBusy('save');
    setSaid(null);
    try {
      if (isDesktop) await desktopBridge.metaSourceSave(source?.id ?? '', name, url, token);
      else {
        const s: ScrapeSource = { id: source?.id ?? `x${Date.now()}`, name: name || 'MetaTube', kind: 'metatube', url, off: source?.off };
        const list = settings.scrapeSources ?? [];
        updateSettings({ scrapeSources: source ? list.map((x) => (x.id === s.id ? s : x)) : [...list, s] });
      }
      resetMetaMisses();
      showToast(tr(source ? 'settings.sources.saved' : 'settings.sources.added'));
      onClose();
    } catch (e) {
      if (my === turn.current) fail(e);
    } finally {
      if (my === turn.current) setBusy('');
    }
  };
  const remove = async () => {
    if (!source) return;
    if (!sure) {
      setSure(true);
      return;
    }
    setBusy('remove');
    try {
      if (isDesktop) await desktopBridge.metaSourceRemove(source.id);
      else updateSettings({ scrapeSources: (settings.scrapeSources ?? []).filter((x) => x.id !== source.id) });
      onClose();
    } catch (e) {
      fail(e);
    } finally {
      setBusy('');
    }
  };
  const edit = (set: (v: string) => void) => (e: React.ChangeEvent<HTMLInputElement>) => {
    set(e.target.value);
    setSaid(null);
  };
  const ready = Boolean(url.trim());

  return (
    <Sheet
      open={open}
      onClose={() => busy !== 'save' && onClose()}
      width={480}
      title={tr(source ? 'settings.sources.edit' : 'settings.sources.add')}
      subtitle={tr('settings.sources.subtitle')}
      footer={
        <>
          {source && (
            <Button variant={sure ? 'danger' : 'ghost'} disabled={Boolean(busy)} onClick={() => void remove()}>
              {tr(sure ? 'servers.confirmRemove' : 'common.remove')}
            </Button>
          )}
          <span className="flex-1" />
          <Button loading={busy === 'test'} disabled={!ready || Boolean(busy)} onClick={() => void test()}>
            {tr('settings.sources.test')}
          </Button>
          <Button variant="primary" loading={busy === 'save'} disabled={!ready || Boolean(busy)} onClick={() => void save()}>
            {tr('common.save')}
          </Button>
        </>
      }
    >
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (ready && !busy) void save();
        }}
      >
        <TextField label={tr('settings.sources.address')} mono data-autofocus value={url} placeholder="http://192.168.1.2:8080" onChange={edit(setUrl)} />
        <PasswordField label={tr('settings.sources.token')} mono value={token} hint={tr('settings.sources.tokenHint')} onChange={edit(setToken)} />
        <TextField label={tr('settings.sources.name')} value={name} maxLength={40} onChange={edit(setName)} />
        {said && (
          <div key={said.text} role="status" className="anim-fade t-xs rounded-[10px] px-3 py-2" style={said.ok ? { background: 'var(--ok-soft)', color: 'var(--ok)' } : { background: 'var(--err-soft)', color: 'var(--err)' }}>
            {said.text}
          </div>
        )}
        <button type="submit" hidden />
      </form>
    </Sheet>
  );
};
