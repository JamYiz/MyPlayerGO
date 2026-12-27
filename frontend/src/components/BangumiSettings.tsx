import React, { useEffect, useState } from 'react';
import { useApp } from '../context/AppStore';
import { useT } from '../i18n';
import { desktopBridge, errorMessage, onDesktopEvent } from '../lib/bridge';
import { relativeTime } from '../lib/servers';
import { Button, PasswordField, SettingGroup, SettingRow, Switch } from './ui/Primitives';
import { Sheet } from './ui/Overlay';
import type { BangumiState } from '../types/app';

/** Where the user makes an access token (Go: bangumi.TokenPage). */
const TOKEN_PAGE = 'https://next.bgm.tv/demo/access-token';

/** Browser preview: ?bangumi=in or lost. */
function preview(): BangumiState {
  const p = new URLSearchParams(window.location.search).get('bangumi');
  return { user: p ? 'moviefan' : '', lost: p === 'lost', synced: p === 'in' ? Date.now() : 0, servers: true };
}

/**
 * 设置 › 账号 › Bangumi: signing in with an access token (Go:
 * service/bangumi.go), who is signed in, 立即同步, and whether media servers'
 * episodes are marked too.
 */
export const BangumiSettings: React.FC = () => {
  const t = useT();
  const { showToast } = useApp();
  const desktop = desktopBridge.isDesktop();
  const [st, setSt] = useState<BangumiState>(() => (desktop ? { user: '', servers: true } : preview()));
  const [open, setOpen] = useState(() => !desktop && new URLSearchParams(window.location.search).get('bangumi') === 'token');
  const [token, setToken] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    if (!desktop) return;
    const off = onDesktopEvent<BangumiState>('myplayergo:bangumi', setSt);
    const load = () => void desktopBridge.bangumiState().then(setSt).catch(() => {});
    const off2 = onDesktopEvent('myplayergo:account-switched', load);
    load();
    return () => {
      off();
      off2();
    };
  }, [desktop]);

  const start = () => {
    setToken('');
    setError('');
    setOpen(true);
  };
  const signIn = async () => {
    if (!token.trim() || busy) return;
    if (!desktop) {
      setSt({ user: 'moviefan', servers: true });
      return setOpen(false);
    }
    setBusy(true);
    setError('');
    try {
      setSt(await desktopBridge.bangumiSignIn(token));
      setOpen(false);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };
  const signOut = () => {
    setSt({ user: '', servers: true });
    if (desktop) void desktopBridge.bangumiSignOut().catch((e) => showToast(errorMessage(e)));
  };

  const problem = st.lost ? t('settings.account.trakt.lost') : st.error;
  const signedIn = Boolean(st.user) && !st.lost;
  return (
    <>
      <SettingGroup title="Bangumi">
        <SettingRow
          icon="tv"
          label={st.user || t('settings.account.bangumi.signInTitle')}
          meta={signedIn && st.synced ? t('account.lastSyncedAt', { time: relativeTime(st.synced) }) : undefined}
          description={problem ? <span style={{ color: 'var(--err)' }}>{problem}</span> : t('settings.account.bangumi.desc')}
          words="bangumi bgm 番组计划"
          last={!signedIn}
          control={
            <div key={signedIn ? 'in' : 'out'} className="anim-fade flex items-center gap-2">
              {signedIn && (
                <Button size="sm" icon="sync" loading={st.syncing} onClick={() => desktop && void desktopBridge.bangumiSyncNow().then(setSt).catch((e) => showToast(errorMessage(e)))}>
                  {t('settings.account.syncNow')}
                </Button>
              )}
              {st.user && (
                <Button size="sm" onClick={signOut}>
                  {t('settings.account.trakt.signOut')}
                </Button>
              )}
              {!signedIn && (
                <Button size="sm" variant="primary" onClick={start}>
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
              description={t('settings.account.bangumi.serversDesc')}
              last
              control={
                <Switch
                  checked={st.servers}
                  onChange={(servers) => {
                    setSt((s) => ({ ...s, servers }));
                    if (desktop) void desktopBridge.bangumiServers(servers).catch((e) => showToast(errorMessage(e)));
                  }}
                  ariaLabel={t('settings.account.trakt.servers')}
                />
              }
            />
          </div>
        )}
      </SettingGroup>
      <Sheet
        open={open}
        onClose={() => setOpen(false)}
        width={420}
        title={t('settings.account.bangumi.signInTitle')}
        footer={
          <>
            <Button icon="external-link" onClick={() => void desktopBridge.openExternal(TOKEN_PAGE).catch(() => {})}>
              {t('settings.account.bangumi.getToken')}
            </Button>
            <div className="flex-1" />
            <Button variant="ghost" onClick={() => setOpen(false)}>
              {t('common.cancel')}
            </Button>
            <Button variant="primary" loading={busy} disabled={!token.trim()} onClick={() => void signIn()}>
              {t('settings.account.trakt.signIn')}
            </Button>
          </>
        }
      >
        <div className="space-y-3 pt-1">
          <PasswordField
            label={t('settings.account.bangumi.token')}
            value={token}
            onChange={(e) => setToken(e.target.value)}
            onKeyDown={(e) => e.key === 'Enter' && void signIn()}
            hint={t('settings.account.bangumi.tokenHint')}
          />
          {error && (
            <div className="t-xs anim-fade" style={{ color: 'var(--err)' }}>
              {error}
            </div>
          )}
        </div>
      </Sheet>
    </>
  );
};
