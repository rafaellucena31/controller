import { useEffect, useState } from 'react';
import type { MemoryRelayInfo } from '../shared';
import type { AgentClient } from './agent';

interface Connector {
  id: string;
  state: string;
  relay: string;
  pin?: string;
}

export function MemoryRelaySettings({ client }: { client: AgentClient }) {
  const [info, setInfo] = useState<MemoryRelayInfo>();
  const [url, setUrl] = useState('');
  const [pin, setPin] = useState('');
  const [token, setToken] = useState('');
  const [link, setLink] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  function show(r: MemoryRelayInfo) {
    setInfo(r);
    setUrl(r.url);
    setPin(r.pin);
    setToken('');
    setLink('');
  }

  function fail(e: unknown) {
    setError(e instanceof Error ? e.message : String(e));
  }

  useEffect(() => {
    let active = true;
    setInfo(undefined);
    setError('');
    client.call<MemoryRelayInfo>('memory.relay.get').then(
      (r) => active && show(r),
      (e) => active && fail(e),
    );
    return () => { active = false; };
  }, [client]);

  async function save(rooms: boolean) {
    const data = rooms ? { url: '' } : { url: url.trim(), pin: pin.trim(), token };
    setBusy(true);
    setError('');
    setMessage('');
    try {
      const { moving } = await client.call<{ moving: number }>('memory.relay.set', { url: data.url, pin: data.pin, preview: true });
      if (moving) {
        const change = moving === 1 ? '1 conector vai mudar' : `${moving} conectores vão mudar`;
        const where = data.url || 'o relay das salas';
        if (!window.confirm(`Mudar para ${where}?\n\n${change} de endereço ou de pin neste hub. Quem consome estas memórias precisa do novo link. A password mantém-se.\n\nGuarda os links originais para os atualizares aqui.`)) return;
      }
      show(await client.call<MemoryRelayInfo>('memory.relay.set', { ...data, expected: moving }));
      setMessage(moving ? 'Guardado. O hub vai voltar a publicar as memórias.' : 'Guardado no hub.');
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  }

  // O segredo do link original fica nesta janela. O hub só fornece o destino.
  async function copyLink() {
    setError('');
    setMessage('');
    setBusy(true);
    try {
      const parts = /^https:\/\/[^/?#]+\/m\/([a-f0-9]{32})#([\w-]{43})(?:&pin=[a-f\d]{64})?$/i.exec(link.trim());
      if (!parts) throw new Error('Cola o link original completo, incluindo o segredo a seguir ao #.');
      const list = await client.call<Connector[]>('memory.conn.list');
      const c = list.find((x) => x.id === parts[1] && x.state !== 'revoking' && x.state !== 'revoked');
      if (!c) throw new Error('Esta instância não tem um conector ativo com esse ID.');
      await navigator.clipboard.writeText(`${c.relay}/m/${c.id}#${parts[2]}${c.pin ? '&pin=' + c.pin : ''}`);
      setLink('');
      setMessage('Link atualizado e copiado. A password é a mesma.');
    } catch (e) {
      fail(e);
    } finally {
      setBusy(false);
    }
  }

  if (!info) return error ? <p className="warn" role="alert">{error}</p> : <p>A ler as definições do hub…</p>;
  return (
    <form className="modal settings-form" onSubmit={(e) => { e.preventDefault(); void save(false); }}
      onChange={() => { setMessage(''); setError(''); }}>
      <h2>Relay das memórias</h2>
      <p>Relay em uso — <strong>{info.own ? 'próprio' : info.rooms ? 'o das salas' : 'nenhum'}</strong></p>
      <p className="hint">Vale para todo o hub, em todas as instâncias. O hub liga-se diretamente ao relay por um túnel cifrado, sem proxy.</p>
      <label>
        Endereço do relay
        <input value={url} onChange={(e) => setUrl(e.target.value)} placeholder="wss://relay.exemplo" spellCheck={false} disabled={busy} />
      </label>
      <label>
        Token do relay
        <input type="password" autoComplete="new-password" value={token} onChange={(e) => setToken(e.target.value)} disabled={busy}
          placeholder={info.hasToken ? 'Deixa vazio para manter se o endereço for o mesmo' : 'Por definir'} />
      </label>
      <label>
        Pin do certificado (SHA-256, opcional)
        <input value={pin} onChange={(e) => setPin(e.target.value)} spellCheck={false} disabled={busy} />
      </label>
      <button type="button" className="secondary" disabled={busy || !info.own || (!info.rooms && !!info.connectors)} onClick={() => void save(true)}>
        Usar o relay das salas
      </button>
      {!info.rooms && <p className="hint">Este hub não tem relay das salas. Sem relay próprio, não pode partilhar memórias.</p>}
      {info.connectors > 0 && (
        <>
          <h3>Atualizar um link</h3>
          <p className="hint">Cola um link desta instância para o copiar com o endereço e o pin em uso. A app não envia o segredo do link ao hub.</p>
          <label>
            Link original
            <input type="password" autoComplete="off" value={link} onChange={(e) => setLink(e.target.value)} disabled={busy}
              onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); void copyLink(); } }} />
          </label>
          <button type="button" className="secondary" disabled={busy || !link.trim()} onClick={() => void copyLink()}>Copiar link atualizado</button>
        </>
      )}
      <div className="actions">
        {error ? <span className="hint warn" role="alert">{error}</span> : <span className="hint" role="status">{busy ? 'A comunicar com o hub…' : message}</span>}
        <button type="submit" disabled={busy || !url.trim()}>Guardar</button>
      </div>
    </form>
  );
}
