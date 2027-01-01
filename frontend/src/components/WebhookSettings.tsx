import React, { useEffect, useState } from 'react';
import { useApp } from '../context/AppStore';
import { useT } from '../i18n';
import { desktopBridge, errorMessage, onDesktopEvent } from '../lib/bridge';
import type { WebhookSettings as Config } from '../types/app';
import { Sheet } from './ui/Overlay';
import { Button, PasswordField, SettingGroup, SettingRow, Switch, TextField } from './ui/Primitives';

const empty: Config = { enabled: false, url: '', sources: [] };

export const WebhookSettings: React.FC = () => {
  const t = useT();
  const { servers, shortcuts, libraries, isDesktop, showToast } = useApp();
  const [saved, setSaved] = useState<Config>(empty);
  const [draft, setDraft] = useState<Config>(empty);
  const [open, setOpen] = useState(false);
  const [token, setToken] = useState('');
  const [clear, setClear] = useState(false);
  const [busy, setBusy] = useState<'test' | 'save'>();
  const [error, setError] = useState('');

  useEffect(() => {
    if (!isDesktop) return;
    let generation = 0;
    const load = () => {
      const id = ++generation;
      setOpen(false);
      setToken('');
      setSaved(empty);
      void desktopBridge.webhookSettings().then((s) => {
        if (id === generation) setSaved(s);
      }).catch((e) => showToast(errorMessage(e)));
    };
    load();
    const off = onDesktopEvent('myplayergo:account-switched', load);
    return () => { generation++; off(); };
  }, [isDesktop, showToast]);

  const sources = [
    { id: 'local', name: t('settings.account.webhook.local') },
    ...libraries.map((l) => ({ id: 'library:' + l.id, name: l.name + ' · ' + t('nav.localLibraries') })),
    ...shortcuts.map((s) => ({ id: 'folder:' + s.id, name: s.name || s.path })),
    ...servers.map((s) => ({ id: 'server:' + s.id, name: s.name + ' · ' + s.protocol })),
  ];
  const selected = draft.sources ?? [];
  const edit = () => {
    setDraft({ ...saved, sources: saved.sources?.filter((id) => sources.some((s) => s.id === id)) ?? [] });
    setToken('');
    setClear(false);
    setError('');
    setOpen(true);
  };
  const select = (id: string, on: boolean) => {
    let next = selected.filter((v) => v !== id);
    if (on) {
      if (id === 'local') next = next.filter((v) => !v.startsWith('folder:') && !v.startsWith('library:'));
      if (id.startsWith('folder:') || id.startsWith('library:')) next = next.filter((v) => v !== 'local');
      next.push(id);
    }
    setDraft({ ...draft, sources: next });
  };
  const submit = async (action: 'test' | 'save') => {
    setBusy(action);
    setError('');
    try {
      if (action === 'test') {
        await desktopBridge.testWebhook(draft, token, clear);
        showToast(t('settings.account.webhook.success'));
      } else {
        setSaved(await desktopBridge.saveWebhook(draft, token, clear));
        setToken('');
        setOpen(false);
      }
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setBusy(undefined);
    }
  };

  return (
    <>
      <SettingGroup title="Webhook">
        <SettingRow
          icon="server"
          label={t('settings.account.webhook.label')}
          meta={t(saved.enabled ? 'common.on' : 'common.off')}
          description={t('settings.account.webhook.desc')}
          words="webhook playback.watched HTTP"
          last
          control={<Button size="sm" onClick={edit}>{t('settings.account.webhook.edit')}</Button>}
        />
      </SettingGroup>
      <Sheet open={open} onClose={() => { if (!busy) { setOpen(false); setToken(''); } }} width={500} title="Webhook"
        footer={
          <>
            <Button loading={busy === 'test'} disabled={!isDesktop || !!busy || !draft.url.trim()} onClick={() => void submit('test')}>
              {t('settings.account.webhook.test')}
            </Button>
            <div className="flex-1" />
            <Button variant="ghost" disabled={!!busy} onClick={() => { setOpen(false); setToken(''); }}>{t('common.cancel')}</Button>
            <Button variant="primary" loading={busy === 'save'} disabled={!isDesktop || !!busy || (draft.enabled && (!draft.url.trim() || !selected.length))} onClick={() => void submit('save')}>
              {t('common.save')}
            </Button>
          </>
        }
      >
        <div className="space-y-4 pt-1">
          <div className="flex items-center justify-between gap-3">
            <span className="t-sm">{t('settings.account.webhook.label')}</span>
            <Switch checked={draft.enabled} onChange={(enabled) => setDraft({ ...draft, enabled })} ariaLabel={t('settings.account.webhook.label')} />
          </div>
          <TextField label={t('settings.account.webhook.url')} value={draft.url} placeholder="http://127.0.0.1:9527/webhook"
            onChange={(e) => setDraft({ ...draft, url: e.target.value })} hint={t('settings.account.webhook.hint')} />
          <PasswordField label={t('settings.account.webhook.token')} value={token} autoComplete="new-password"
            placeholder={saved.hasToken && !clear ? t('settings.account.webhook.saved') : ''}
            onChange={(e) => { setToken(e.target.value); setClear(false); }} />
          {saved.hasToken && (
            <div className="flex items-center justify-between gap-3 t-sm">
              {t('settings.account.webhook.remove')}
              <Switch size="sm" checked={clear} onChange={(on) => { setClear(on); setToken(''); }} ariaLabel={t('settings.account.webhook.remove')} />
            </div>
          )}
          <div>
            <div className="field-label">{t('settings.account.webhook.sources')}</div>
            <div className="max-h-44 overflow-auto">
              {sources.map(({ id, name }) => (
                <div className="flex items-center justify-between gap-3 py-2 t-sm" key={id}>
                  <span className="truncate" title={name}>{name}</span>
                  <Switch size="sm" checked={selected.includes(id)} ariaLabel={name} onChange={(on) => select(id, on)} />
                </div>
              ))}
            </div>
            <p className="t-xs mt-2" style={{ color: 'var(--ink-3)' }}>{t('settings.account.webhook.scope')}</p>
          </div>
          {error && <div role="alert" className="t-xs" style={{ color: 'var(--err)' }}>{error}</div>}
        </div>
      </Sheet>
    </>
  );
};
