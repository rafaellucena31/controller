import { useEffect, useRef, useState } from 'react';
import { EditorView, basicSetup } from 'codemirror';
import { oneDark } from '@codemirror/theme-one-dark';
import type { ConversationFile, FileInfo, FileText } from '../shared';
import { fileLanguage } from './fileLanguage';
import { fmtSize } from './chat';
import './files.css';

const api = window.compilot;
const action = { created: 'criado', modified: 'alterado', deleted: 'apagado', shared: 'partilhado' };
const kind = { binary: 'binário', missing: 'já não existe', large: 'excede 2 MiB', unavailable: 'indisponível', text: '' };
const discard = 'Há alterações por guardar. Queres descartá-las?';
const errorText = (e: unknown) => e instanceof Error ? e.message.replace(/^Error invoking remote method '[^']+': (Error: )?/, '') : String(e);

// Ícones da linha do repositório, no traço dos outros ícones da app.
const ico = { width: 13, height: 13, viewBox: '0 0 24 24', fill: 'none', stroke: 'currentColor', strokeWidth: 1.8, strokeLinecap: 'round' as const, strokeLinejoin: 'round' as const, className: 'ico', 'aria-hidden': true };
const IconRepo = () => <svg {...ico}><path d="M5 4.5A1.5 1.5 0 0 1 6.5 3H19v15H6.5A1.5 1.5 0 0 0 5 19.5z" /><path d="M5 19.5A1.5 1.5 0 0 0 6.5 21H19v-3" /></svg>;
const IconBranch = () => <svg {...ico}><path d="M6 3v12" /><circle cx="18" cy="6" r="3" /><circle cx="6" cy="18" r="3" /><path d="M18 9a9 9 0 0 1-9 9" /></svg>;
const IconCommit = () => <svg {...ico}><circle cx="12" cy="12" r="3" /><path d="M3 12h6" /><path d="M15 12h6" /></svg>;
const IconFolder = () => <svg {...ico}><path d="M4 20h16a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.7-.9l-.8-1.2A2 2 0 0 0 7.9 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2z" /></svg>;

function useFiles(session: string, connected: boolean, active: boolean, details = false) {
  const [list, setList] = useState<ConversationFile[]>([]);
  const [error, setError] = useState('');
  useEffect(() => {
    if (!connected) return;
    let stopped = false;
    let timer: number;
    async function refresh() {
      try {
        const files = await api.sessionFiles(session, details);
        if (!stopped) { setList(files); setError(''); }
      } catch (e) {
        if (!stopped) setError(errorText(e));
      }
      if (!stopped && active) timer = window.setTimeout(refresh, 2000);
    }
    void refresh();
    return () => { stopped = true; clearTimeout(timer); };
  }, [session, connected, active, details]);
  return { list, error };
}

interface Props {
  session: string;
  connected: boolean;
  active: boolean;
}

export function FilesButton({ open, ...props }: Props & { open: () => void }) {
  const { list, error } = useFiles(props.session, props.connected, props.active);
  return <button className="secondary files-button" disabled={!props.connected} onClick={open}
    title={error || 'Ficheiros alterados pelas ferramentas nesta conversa'}>Ficheiros ({error ? '–' : list.length})</button>;
}

function FileRow({ file, session, selected, select, refresh }: {
  file: ConversationFile; session: string; selected: boolean; select: () => void; refresh: number;
}) {
  const [localInfo, setInfo] = useState<FileInfo>();
  const info = file.local ? localInfo : file.info;
  const [error, setError] = useState('');
  useEffect(() => {
    if (!file.local) return;
    let stopped = false;
    api.fileInfo(session, file.path).then(v => { if (!stopped) setInfo(v); },
      () => { if (!stopped) setInfo({ kind: 'unavailable' }); });
    return () => { stopped = true; };
  }, [file.local, file.path, file.last, session, refresh]);
  const name = file.path.split(/[\\/]/).pop()!;
  const folder = file.path.slice(0, -name.length);
  return <div className={'files-row' + (selected ? ' selected' : '')}>
    <button className="files-entry" title={file.path} disabled={!file.local || info?.kind !== 'text'} onClick={select}>
      <strong>{name}</strong>
      <span className="files-folder" dir="rtl"><bdi>{folder}</bdi></span>
      <span className="files-tags">
        <span className={file.action}>{action[file.action]}</span>
        {!file.local && <span>{file.host || file.instance || 'hub'}</span>}
        {info && kind[info.kind] && <span>{kind[info.kind]}</span>}
        {info?.size != null && <span>{info.size < 1024 ? info.size + ' B' : fmtSize(info.size)}</span>}
      </span>
      <small title={'Primeira alteração em ' + new Date(file.first).toLocaleString('pt-PT')}>
        {new Date(file.last).toLocaleString('pt-PT', { dateStyle: 'short', timeStyle: 'short' })} · {file.engine === 'agent' ? 'Agente' : file.engine === 'claude' ? 'Claude' : 'Codex'}{file.action !== 'shared' && <> · {file.count}×</>}
      </small>
    </button>
    {(info?.repo || file.local) && <div className="files-repo">
      {info?.repo && <span title="Repositório"><IconRepo />{info.repo.name}</span>}
      {info?.repo?.branch && <span title="Branch"><IconBranch />{info.repo.branch}</span>}
      {info?.repo?.commit && <span title={info.repo.branch ? 'Último commit da branch' : 'Commit (sem branch: HEAD destacado)'}><IconCommit /><code>{info.repo.commit}</code></span>}
      {file.local && <button className="files-link" title={'Mostrar na pasta — ' + folder}
        onClick={() => api.fileShow(session, file.path).catch(e => setError(errorText(e)))}>
        <IconFolder />Mostrar na pasta
      </button>}
    </div>}
    {error && <small role="alert">{error}</small>}
  </div>;
}

interface DocumentState { path: string; data: FileText }

export function FilesPanel({ session, connected, active, locked, close }: Props & { locked: boolean; close: () => void }) {
  const { list, error } = useFiles(session, connected && !locked, active, true);
  const [filter, setFilter] = useState('all');
  const [doc, setDoc] = useState<DocumentState>();
  const [dirty, setDirty] = useState(false);
  const [pending, setPending] = useState(false);
  const [notice, setNotice] = useState('');
  const [refresh, setRefresh] = useState(0);
  const dialog = useRef<HTMLDialogElement>(null);
  const parent = useRef<HTMLDivElement>(null);
  const editor = useRef<EditorView | null>(null);
  const saved = useRef<FileText | null>(null);
  const [language, setLanguage] = useState('');
  useEffect(() => {
    const panel = dialog.current!;
    if (!locked) panel.showModal();
    return () => panel.close();
  }, [locked]);
  useEffect(() => {
    if (!doc) return;
    const mode = fileLanguage(doc.path);
    setLanguage(mode.name);
    saved.current = doc.data;
    const view = new EditorView({
      parent: parent.current!,
      doc: doc.data.text,
      extensions: [basicSetup, oneDark, mode.extension, EditorView.updateListener.of(update => {
        if (update.docChanged) setDirty(update.state.doc.toString() !== saved.current?.text);
      })],
    });
    editor.current = view;
    view.focus();
    return () => { view.destroy(); editor.current = null; };
  }, [doc]);
  useEffect(() => {
    const leave = (e: BeforeUnloadEvent) => {
      if (dirty) { e.preventDefault(); e.returnValue = false; }
    };
    window.addEventListener('beforeunload', leave);
    return () => window.removeEventListener('beforeunload', leave);
  }, [dirty]);

  async function select(path: string) {
    if (pending || path === doc?.path || (dirty && !window.confirm(discard))) return;
    setPending(true);
    setNotice('');
    try {
      const data = await api.fileOpen(session, path);
      setDoc({ path, data });
      setDirty(false);
    } catch (e) { setNotice(errorText(e)); setRefresh(x => x + 1); }
    finally { setPending(false); }
  }

  async function save() {
    if (!doc || !saved.current || !editor.current || !dirty || pending) return;
    const data = { ...saved.current, text: editor.current.state.doc.toString() };
    setPending(true);
    setNotice('');
    try {
      for (;;) {
        const result = await api.fileSave(session, doc.path, data);
        data.version = result.version;
        if (!result.conflict) break;
        if (!window.confirm(result.version === 'missing' ? 'O ficheiro foi apagado. Queres voltar a criá-lo?'
          : 'O ficheiro mudou no disco. Queres escrever por cima da versão atual?')) return;
      }
      saved.current = data;
      setDirty(editor.current.state.doc.toString() !== data.text);
      setRefresh(x => x + 1);
    } catch (e) { setNotice(errorText(e)); }
    finally { setPending(false); }
  }

  function dismiss() {
    if (!pending && (!dirty || window.confirm(discard))) close();
  }
  const visible = list.filter(f => filter === 'all' || filter === f.action);
  return <dialog ref={dialog} className="files-panel" aria-label="Ficheiros da conversa"
    onCancel={e => { e.preventDefault(); dismiss(); }}
    onKeyDownCapture={e => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') { e.preventDefault(); void save(); }
    }}>
    <div className="files-top">
      <strong>Ficheiros da conversa ({list.length})</strong>
      <button className="secondary" disabled={pending} onClick={dismiss}>Fechar</button>
    </div>
    {(notice || error) && <div role="alert">{notice || error}</div>}
    <div className="files-body">
      <aside>
        <div className="files-filters">
          {Object.entries({ all: 'Todos', created: 'Criados', modified: 'Alterados', shared: 'Partilhados' }).map(([id, name]) =>
            <button key={id} aria-pressed={filter === id} onClick={() => setFilter(id)}>{name}</button>)}
        </div>
        <div className="files-list">
          {visible.map(f => <FileRow key={JSON.stringify([f.machine, f.host, f.path])} session={session} file={f}
            selected={f.local && doc?.path === f.path} select={() => void select(f.path)} refresh={refresh} />)}
          {!visible.length && <p>Sem ficheiros para mostrar.</p>}
        </div>
      </aside>
      <section>
        {doc ? <>
          <div className="files-top">
            <strong title={doc.path}>{doc.path.split(/[\\/]/).pop()}{dirty ? ' •' : ''}</strong>
            <small>{language} · UTF-8{doc.data.bom ? ' BOM' : ''} · {doc.data.eol === '\r\n' ? 'CRLF' : 'LF'}</small>
            <button title="Guardar (Ctrl+S)" disabled={!dirty || pending} onClick={() => void save()}>Guardar</button>
          </div>
          <div className="files-editor" ref={parent} />
        </> : <p>Escolhe um ficheiro de texto desta máquina para o ver ou editar.</p>}
      </section>
    </div>
  </dialog>;
}
