import React, { useEffect, useRef, useState } from 'react';
import { useApp } from '../context/AppStore';
import { useT } from '../i18n';
import { desktopBridge, errorMessage, onDesktopEvent } from '../lib/bridge';
import { relativeTime } from '../lib/servers';
import { Button, IconButton, SettingGroup, SettingRow, Switch } from './ui/Primitives';
import { Sheet } from './ui/Overlay';
import type { TraktState } from '../types/app';

/** Browser preview: ?trakt=code, in or lost. */
function preview(): TraktState {
  const p = new URLSearchParams(window.location.search).get('trakt');
  if (p === 'code') return { user: '', servers: true, code: 'LB486RSL', url: 'https://auth.trakt.tv/activate/LB486RSL' };
  if (p === 'in') return { user: 'moviefan', servers: true, synced: Date.now() };
  if (p === 'lost') return { user: 'moviefan', servers: true, lost: true };
  return { user: '', servers: true };
}

/**
 * 设置 › 账号 › Trakt: signing in with a code confirmed on Trakt's page (Go
 * waits for it: service/trakt.go), who is signed in, and 立即同步.
 */
export const TraktSettings: React.FC = () => {
  const t = useT();
  const { showToast } = useApp();
  const desktop = desktopBridge.isDesktop();
  const [st, setSt] = useState<TraktState>(() => (desktop ? { user: '', servers: true } : preview()));
  const [starting, setStarting] = useState(false);
  const signing = useRef(false);

  useEffect(() => {
    if (!desktop) return;
    const off = onDesktopEvent<TraktState>('myplayergo:trakt', setSt);
    // An account switch changes who is signed in.
    const load = () => void desktopBridge.traktState().then(setSt).catch(() => {});
    const off2 = onDesktopEvent('myplayergo:account-switched', load);
    load();
    return () => {
      off();
      off2();
      if (signing.current) void desktopBridge.traktSignInCancel().catch(() => {});
    };
  }, [desktop]);
  signing.current = Boolean(st.code);

  const signIn = async () => {
    if (!desktop) return setSt({ user: '', servers: true, code: 'LB486RSL', url: '#' });
    setStarting(true);
    try {
      const s = await desktopBridge.traktSignIn();
      setSt(s);
      if (s.url) void desktopBridge.openExternal(s.url).catch(() => {});
    } catch (err) {
      showToast(errorMessage(err));
    } finally {
      setStarting(false);
    }
  };
  const cancel = () => {
    setSt((s) => ({ ...s, code: undefined, url: undefined }));
    if (desktop) void desktopBridge.traktSignInCancel().catch(() => {});
  };
  const signOut = () => {
    setSt({ user: '', servers: true });
    if (desktop) void desktopBridge.traktSignOut().catch((e) => showToast(errorMessage(e)));
  };
  const copy = () => {
    if (st.code) void navigator.clipboard?.writeText(st.code).then(() => showToast(t('settings.account.trakt.copied'))).catch(() => {});
  };

  const problem = st.lost ? t('settings.account.trakt.lost') : st.error;
  const signedIn = Boolean(st.user) && !st.lost;
  return (
    <>
      <SettingGroup title="Trakt">
        <SettingRow
          icon="history"
          label={st.user || t('settings.account.trakt.sheetTitle')}
          meta={signedIn && st.synced ? t('account.lastSyncedAt', { time: relativeTime(st.synced) }) : undefined}
          description={problem ? <span style={{ color: 'var(--err)' }}>{problem}</span> : t('settings.account.trakt.desc')}
          words="trakt"
          last={!signedIn}
          control={
            <div key={signedIn ? 'in' : 'out'} className="anim-fade flex items-center gap-2">
              {signedIn && (
                <Button size="sm" icon="sync" loading={st.syncing} onClick={() => desktop && void desktopBridge.traktSyncNow().then(setSt).catch((e) => showToast(errorMessage(e)))}>
                  {t('settings.account.syncNow')}
                </Button>
              )}
              {st.user && (
                <Button size="sm" onClick={signOut}>
                  {t('settings.account.trakt.signOut')}
                </Button>
              )}
              {!signedIn && (
                <Button size="sm" variant="primary" loading={starting} onClick={() => void signIn()}>
                  {t('settings.account.trakt.signIn')}
                </Button>
              )}
            </div>
          }
        />
        {signedIn && (
          <div className="anim-fade">
            <SettingRow
              icon="server"
              label={t('settings.account.trakt.servers')}
              description={t('settings.account.trakt.serversDesc')}
              last
              control={
                <Switch
                  checked={st.servers}
                  onChange={(servers) => {
                    setSt((x) => ({ ...x, servers }));
                    if (desktop) void desktopBridge.traktServers(servers).catch((e) => showToast(errorMessage(e)));
                  }}
                  ariaLabel={t('settings.account.trakt.servers')}
                />
              }
            />
          </div>
        )}
      </SettingGroup>
      <Sheet
        open={Boolean(st.code)}
        onClose={cancel}
        width={400}
        title={t('settings.account.trakt.sheetTitle')}
        footer={
          <>
            <span className="t-xs flex-1" style={{ color: 'var(--ink-3)' }}>
              {t('settings.account.trakt.waiting')}
            </span>
            <Button variant="ghost" onClick={cancel}>
              {t('common.cancel')}
            </Button>
            <Button variant="primary" icon="external-link" onClick={() => st.url && void desktopBridge.openExternal(st.url).catch(() => {})}>
              {t('settings.account.trakt.openPage')}
            </Button>
          </>
        }
      >
        <div className="space-y-3 pt-1">
          <div className="t-sm" style={{ color: 'var(--ink-2)' }}>
            {t('settings.account.trakt.hint')}
          </div>
          <div className="flex items-center justify-between rounded-[12px] py-3 pr-3 pl-5" style={{ background: 'var(--ctl-base)' }}>
            <span className="t-mono" style={{ fontSize: 26, fontWeight: 600, letterSpacing: '0.14em', color: 'var(--ink-1)', userSelect: 'text' }}>
              {st.code}
            </span>
            <IconButton icon="copy" label={t('settings.account.trakt.copy')} onClick={copy} />
          </div>
        </div>
      </Sheet>
    </>
  );
};
