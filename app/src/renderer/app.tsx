import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { hubAddressError, LOCK_BACKGROUNDS, LOCK_REVEAL_CLICKS, machineDisplayName, MAX_MACHINE_NAME, NOTIFY_SOUNDS, type MachineShare, type AgentState, type AppearanceInfo, type CompilotApi, type CopilotInfo, type Executor, type PublicSettings, type SettingsPatch } from '../shared';
import { AgentClient, fetchImage, imageCache, type AdminStatus, type AttachResult, type CodexInfo, type ExtractConfig, type ExtractInfo, type HistoryMessage, type LinkStatus, type Plan, type Project, type Session, type TurnResult } from './agent';
import { settleAgents, toolDetail, toolName, type AgentRun } from './agents';
import { AgentsBadge, AgentsCtx } from './agents-ui';
import { EFFORTS, EngineCtx, ImageLoaderCtx, MAX_ATTACHMENTS, MAX_ATTACH_BYTES, MODELS, MessageView, appendText, applyClaudeEvent, closeReply, fmtSize, fromPhone, historyMsg, replayText, splitForInject, textMsg, toBase64, upsertTool, type Att, type Engine, type Msg } from './chat';
import { CoworkDialog, IconPeople, type Share, useCoworkLinks } from './coworking';
import { IconLock, LockScreen, lockBackgroundStyle, lockImageUrl } from './lock';
import { EnvView } from './envvars';
import { AssessmentView } from './assessment';
import { MemoryAutoSettings } from './memauto';
import { createProjectWithMemory, ProjectExternalPicker, type ExternalPicks } from './memconnectors';
import { MemoryRelaySettings } from './memrelay';
import { MemoryLinks, MemoryView, useMemoryReview } from './memory';
import { PlansView } from './plans';
import { moveInLists, patchSession, restoreExpanded, shortPath, unlistedChats, withExpanded, type ProjectSessions } from './projects';
import { playNotifySound } from './sound';
import { clearUnseen, dropUnseenProject, markUnseen, moveUnseen, parseUnseen, projectUnseen, type Unseen } from './unseen';
import { trackUsage, UsageLine, useSessionUsage } from './usage';
import './styles.css';
import { FilesButton, FilesPanel } from './files';

declare global {
  interface Window {
    compilot: CompilotApi;
  }
}
const api = window.compilot;

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e));
/** A mensagem de um erro vindo do processo principal, sem o prefixo do Electron. */
const cleanErr = (e: unknown) => errText(e).replace(/^Error invoking remote method '[^']+': (Error: )?/, '');

// ---------------------------------------------------------------- opções

type Mode = 'bypassPermissions' | 'readonly' | 'plan';

interface ChatOptions {
  model: string; // '' = o modelo por omissão do Claude Code
  effort: string; // '' = o esforço por omissão
  mode: Mode;
  /** Motor das conversas novas. */
  engine: Engine;
  /** Modelo e esforço das conversas com o Codex ('' = os do Codex). */
  codexModel: string;
  codexEffort: string;
}

/** Valor da opção «outro…» na lista de modelos das Definições. */
const OTHER_MODEL = '\u0000outro';

function loadOptions(): ChatOptions {
  const def: ChatOptions = { model: '', effort: '', mode: 'bypassPermissions', engine: 'claude', codexModel: '', codexEffort: '' };
  try {
    const o = JSON.parse(localStorage.getItem('compilot.options') ?? '{}');
    return {
      model: typeof o.model === 'string' ? o.model : '',
      effort: EFFORTS.includes(o.effort) ? o.effort : '',
      mode: o.mode === 'plan' || o.mode === 'readonly' ? o.mode : 'bypassPermissions',
      engine: o.engine === 'codex' ? 'codex' : 'claude',
      codexModel: typeof o.codexModel === 'string' ? o.codexModel : '',
      codexEffort: typeof o.codexEffort === 'string' ? o.codexEffort : '',
    };
  } catch {
    return def;
  }
}

/** Conversas em que o Copilot é o executor (id da conversa -> true). */
function loadWorkflows(): Record<string, boolean> {
  try {
    const o = JSON.parse(localStorage.getItem('compilot.workflows') ?? '{}');
    const out: Record<string, boolean> = {};
    for (const k of Object.keys(o ?? {})) if (k && o[k] === true) out[k] = true;
    return out;
  } catch {
    return {};
  }
}

function saveWorkflows(w: Record<string, boolean>): Record<string, boolean> {
  try {
    const keep: Record<string, boolean> = {};
    for (const k of Object.keys(w)) if (k && w[k]) keep[k] = true;
    localStorage.setItem('compilot.workflows', JSON.stringify(keep));
  } catch {
    /* sem armazenamento: vale só nesta sessão */
  }
  return w;
}

/** Conversas em controlo remoto na última vez que se viu a lista (projeto -> ids). */
function loadRemotes(): Record<string, string[]> {
  try {
    const o = JSON.parse(localStorage.getItem('compilot.remotes') ?? '{}');
    const out: Record<string, string[]> = {};
    for (const k of Object.keys(o ?? {})) if (Array.isArray(o[k]) && o[k].length) out[k] = o[k];
    return out;
  } catch {
    return {};
  }
}

function saveRemotes(r: Record<string, string[]>): void {
  try {
    localStorage.setItem('compilot.remotes', JSON.stringify(r));
  } catch {
    /* sem armazenamento: ao abrir é preciso ligar à mão */
  }
}

/** Guarda se o utilizador quer estar ligado ao hub («Desligar» vale também para a próxima abertura). */
function saveLinkWanted(on: boolean): void {
  try {
    localStorage.setItem('compilot.link', on ? 'on' : 'off');
  } catch {
    /* sem armazenamento: ao abrir é preciso ligar à mão */
  }
}

/** Guarda se há links de coworking desta máquina, para a próxima abertura. */
function saveHasShares(on: boolean): void {
  try {
    localStorage.setItem('compilot.cowork', on ? 'on' : 'off');
  } catch {
    /* sem armazenamento: ao abrir é preciso ligar à mão */
  }
}

/**
 * Ao abrir liga-se sozinho? Só se ficou ligado, e se houver para quê: a app
 * arranca com o Windows (é para estar ligada sem ninguém lhe mexer), ou há
 * conversas em controlo remoto ou links de coworking.
 */
function linksOnOpen(atLogin: boolean): boolean {
  try {
    return localStorage.getItem('compilot.link') === 'on' && (atLogin || Object.keys(loadRemotes()).length > 0 || localStorage.getItem('compilot.cowork') === 'on');
  } catch {
    return false;
  }
}

function saveOptions(o: ChatOptions): void {
  try {
    localStorage.setItem('compilot.options', JSON.stringify(o));
  } catch {
    /* sem armazenamento: as opções valem só nesta sessão */
  }
}

/** Um pedido a correr no hub, para o retomar: a conversa, o id dele e quantos eventos já chegaram. */
interface Track {
  sid: string;
  turn: string;
  seen: number;
}

/** Um pedido retomado que acabou mal: o erro é dele, não da ligação. */
class TurnError extends Error {}

const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

const NOTE_OFFLINE = 'Sem ligação ao hub. O pedido continua a correr lá; o COMPILOT volta a acompanhá-lo quando a ligação voltar.';
const NOTE_LIVE = 'A ligação caiu a meio. Com o controlo remoto ligado o pedido continua no hub; o resto aparece aqui quando a ligação voltar.';

/**
 * Campo do nome da conversa. Guarda o texto em estado próprio: numa conversa
 * longa, redesenhar a app inteira a cada tecla tornava a escrita lentíssima.
 */
function RenameInput({
  initial,
  onDone,
  onCancel,
  className = 'rename',
  maxLength = 120,
  label = 'Nome da conversa',
  placeholder,
}: {
  initial: string;
  onDone: (title: string) => void;
  onCancel: () => void;
  className?: string;
  maxLength?: number;
  label?: string;
  placeholder?: string;
}) {
  const [value, setValue] = useState(initial);
  const ended = useRef(false); // Enter/Esc já trataram; o blur que vem a seguir não grava
  return (
    <input
      className={className}
      autoFocus
      value={value}
      maxLength={maxLength}
      spellCheck={false}
      aria-label={label}
      placeholder={placeholder}
      onClick={(e) => e.stopPropagation()}
      onChange={(e) => setValue(e.target.value)}
      onFocus={(e) => e.currentTarget.select()}
      onKeyDown={(e) => {
        if (e.key !== 'Enter' && e.key !== 'Escape') return;
        ended.current = true;
        if (e.key === 'Enter') onDone(value);
        else onCancel();
      }}
      onBlur={() => {
        if (!ended.current) onDone(value);
      }}
    />
  );
}

// ---------------------------------------------------------------- compositor

const COMMANDS: { cmd: string; help: string }[] = [
  { cmd: '/model', help: 'muda o modelo: /model sonnet (sem nome: o de omissão)' },
  { cmd: '/effort', help: 'muda o esforço: /effort high (low, medium, high, xhigh, max)' },
  { cmd: '/plan', help: 'modo de planeamento' },
  { cmd: '/bypass', help: 'pode alterar ficheiros e correr comandos nas pastas autorizadas (omissão)' },
  { cmd: '/readonly', help: 'só lê os ficheiros desta máquina' },
  { cmd: '/copilot', help: 'liga ou desliga o Copilot como executor nesta conversa' },
  { cmd: '/fork', help: 'continua esta conversa numa cópia nova' },
  { cmd: '/new', help: 'começa uma conversa nova' },
  { cmd: '/artefacto', help: 'abre um artefacto do claude.ai no browser, pelo hub: /artefacto <link>' },
  { cmd: '/copia', help: 'abre a cópia de um artefacto guardada no hub, sem rede: /copia <link>' },
  { cmd: '/browser', help: 'abre o browser que navega pelo hub: /browser [endereço]' },
];

function Composer(p: {
  disabled: boolean;
  placeholder: string;
  busy: boolean;
  options: ChatOptions;
  setOptions: (o: ChatOptions) => void;
  /** O que «omissão» quer dizer (das Definições; vazio = o do Claude Code). */
  defaultModel: string;
  defaultEffort: string;
  /** O motor desta conversa, e se já não pode mudar (a conversa já começou). */
  engine: Engine;
  engineFixed: boolean;
  /** O Codex do hub; null = o hub não o tem. */
  codex: CodexInfo | null;
  canFork: boolean;
  onFork: () => void;
  onNew: () => void;
  workflow: boolean;
  setWorkflow: (on: boolean) => void;
  copilot: boolean;
  onSend: (prompt: string, atts: Att[]) => void;
  onCancel: () => void;
  onArtifact: (url: string) => void;
  /** Pedidos desta conversa à espera da resposta atual. */
  queue: { id: number; prompt: string; files: number }[];
  onUnqueue: (id: number) => void;
}) {
  const [draft, setDraft] = useState('');
  const [atts, setAtts] = useState<Att[]>([]);
  const [note, setNote] = useState('');
  const [over, setOver] = useState(false);
  const ta = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  // Compositor recolhido: só a caixa e o botão de enviar. Fica assim entre arranques.
  const [compact, setCompactState] = useState(() => localStorage.getItem('compilot.composer') === 'compact');
  function setCompact(on: boolean) {
    localStorage.setItem('compilot.composer', on ? 'compact' : 'full');
    setCompactState(on);
    ta.current?.focus();
  }

  // Conversa com o Codex: os modelos e os esforços são os que o Codex CLI do hub anuncia.
  const codexOn = p.engine === 'codex';
  const codexModels = p.codex?.models ?? [];
  const codexModel = codexModels.find((m) => m.slug === (p.options.codexModel || p.codex?.default));
  const codexEfforts = codexModel?.efforts ?? [];
  /** Muda o modelo do Codex; o esforço só fica se o modelo novo o aceitar. */
  function setCodexModel(slug: string) {
    const next = codexModels.find((m) => m.slug === (slug || p.codex?.default));
    const keep = p.options.codexEffort !== '' && !!next?.efforts.includes(p.options.codexEffort);
    p.setOptions({ ...p.options, codexModel: slug, codexEffort: keep ? p.options.codexEffort : '' });
  }

  useEffect(() => {
    const el = ta.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = Math.min(el.scrollHeight, 280) + 'px';
  }, [draft]);

  useEffect(() => {
    if (!note) return;
    const t = setTimeout(() => setNote(''), 6000);
    return () => clearTimeout(t);
  }, [note]);

  async function addFiles(files: File[]) {
    const next = atts.slice();
    let total = next.reduce((n, a) => n + a.size, 0);
    for (const f of files) {
      if (next.length >= MAX_ATTACHMENTS) {
        setNote(`No máximo ${MAX_ATTACHMENTS} anexos por pedido.`);
        break;
      }
      if (total + f.size > MAX_ATTACH_BYTES) {
        setNote(`${f.name} não cabe: o limite é ${fmtSize(MAX_ATTACH_BYTES)} por pedido.`);
        continue;
      }
      if (f.size === 0) continue;
      total += f.size;
      const isImage = /^image\/(png|jpeg|gif|webp)$/.test(f.type);
      next.push({
        name: f.name || (isImage ? 'imagem.png' : 'anexo'),
        mediaType: f.type,
        data: toBase64(await f.arrayBuffer()),
        size: f.size,
        url: isImage ? URL.createObjectURL(f) : undefined,
      });
    }
    setAtts(next);
    ta.current?.focus();
  }

  /** Trata os comandos locais. Devolve false se o texto é para o Claude. */
  function runCommand(text: string): boolean {
    const [cmd, ...rest] = text.split(/\s+/);
    const arg = rest.join(' ').trim();
    const o = p.options;
    switch (cmd.toLowerCase()) {
      case '/model': {
        const unset = arg === '' || /^(default|omiss[aã]o)$/i.test(arg);
        if (codexOn) {
          if (!unset && !codexModels.some((m) => m.slug === arg)) {
            setNote(`O Codex não tem esse modelo. Usa: ${codexModels.map((m) => m.slug).join(', ')}.`);
            return true;
          }
          setCodexModel(unset ? '' : arg);
        } else {
          if (!unset && !/^[A-Za-z0-9][A-Za-z0-9._\[\]-]{0,63}$/.test(arg)) {
            setNote('Nome de modelo inválido.');
            return true;
          }
          p.setOptions({ ...o, model: unset ? '' : arg });
        }
        setNote(unset ? 'Modelo: o de omissão' : `Modelo: ${arg}`);
        return true;
      }
      case '/effort': {
        const e = arg.toLowerCase();
        const allowed = codexOn ? codexEfforts : EFFORTS;
        if (e && !allowed.includes(e)) {
          setNote(`Esforço inválido. Usa: ${allowed.join(', ')}.`);
          return true;
        }
        p.setOptions(codexOn ? { ...o, codexEffort: e } : { ...o, effort: e });
        setNote(e ? `Esforço: ${e}` : 'Esforço: o de omissão');
        return true;
      }
      case '/plan':
        p.setOptions({ ...o, mode: 'plan' });
        setNote('Modo: planear');
        return true;
      case '/bypass':
        p.setOptions({ ...o, mode: 'bypassPermissions' });
        setNote('Modo: bypass permissions');
        return true;
      case '/readonly':
        p.setOptions({ ...o, mode: 'readonly' });
        setNote('Modo: só leitura');
        return true;
      case '/copilot':
        p.setWorkflow(!p.workflow);
        setNote(p.workflow ? 'Copilot desligado nesta conversa' : 'Copilot como executor nesta conversa');
        return true;
      case '/fork':
        if (p.canFork) p.onFork();
        else setNote('Abre primeiro a conversa que queres bifurcar.');
        return true;
      case '/new':
        p.onNew();
        return true;
      case '/artefacto':
      case '/artifact':
        if (!arg) setNote('Usa: /artefacto <link do artefacto no claude.ai>');
        else void api.openBrowser(arg);
        return true;
      case '/copia':
      case '/cópia':
        if (!arg) setNote('Usa: /copia <link do artefacto no claude.ai>');
        else p.onArtifact(arg);
        return true;
      case '/browser':
      case '/navegar':
        void api.openBrowser(arg || undefined);
        return true;
      default:
        return false;
    }
  }

  function submit() {
    const text = draft.trim();
    if (text.startsWith('/') && runCommand(text)) {
      setDraft('');
      return;
    }
    if (p.disabled || (!text && atts.length === 0)) return;
    p.onSend(text || 'Vê os anexos.', atts);
    setDraft('');
    setAtts([]);
  }

  function onKey(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      submit();
    }
  }

  const suggestions = /^\/[a-z]*$/i.test(draft) ? COMMANDS.filter((c) => c.cmd.startsWith(draft.toLowerCase())) : [];
  const customModel = p.options.model !== '' && !MODELS.includes(p.options.model);
  // O que está escolhido, para se ver sem abrir as opções.
  const summary = [
    p.options.mode === 'plan' ? 'Plan mode' : p.options.mode === 'readonly' ? 'Só leitura' : 'Bypass permissions',
    codexOn ? 'Codex' : 'Claude',
    codexOn ? p.options.codexModel || p.codex?.default || 'modelo por omissão' : p.options.model || p.defaultModel || 'modelo por omissão',
    codexOn ? p.options.codexEffort || codexModel?.default_effort || '' : p.options.effort || p.defaultEffort || '',
    !codexOn && p.workflow ? 'Copilot executa' : '',
  ]
    .filter(Boolean)
    .join(' · ');

  return (
    <div className="composer">
      {p.queue.length > 0 && (
        <div className="queue" title="Seguem por ordem, cada um quando a resposta anterior acabar">
          {p.queue.map((q, i) => (
            <div key={q.id} className="queued">
              <span className="muted">{i === 0 ? 'A seguir' : 'Na fila'}</span>
              <span className="queued-text">{q.prompt}</span>
              {q.files > 0 && <span className="muted">+{q.files} anexo{q.files === 1 ? '' : 's'}</span>}
              <button className="link" title="Tirar da fila" onClick={() => p.onUnqueue(q.id)}>
                ×
              </button>
            </div>
          ))}
        </div>
      )}
      {suggestions.length > 0 && (
        <div className="suggest">
          {suggestions.map((c) => (
            <button
              key={c.cmd}
              className="item"
              onMouseDown={(e) => {
                e.preventDefault();
                setDraft(c.cmd + ' ');
                ta.current?.focus();
              }}
            >
              <span className="cmd">{c.cmd}</span>
              <span className="muted">{c.help}</span>
            </button>
          ))}
        </div>
      )}
      <div
        className={'box' + (compact ? ' compact' : '') + (over ? ' over' : '') + (p.disabled ? ' disabled' : '')}
        onDragOver={(e) => {
          if (p.disabled) return;
          e.preventDefault();
          setOver(true);
        }}
        onDragLeave={() => setOver(false)}
        onDrop={(e) => {
          e.preventDefault();
          setOver(false);
          if (!p.disabled && e.dataTransfer.files.length) void addFiles([...e.dataTransfer.files]);
        }}
      >
        {atts.length > 0 && (
          <div className="atts">
            {atts.map((a, i) => (
              <div key={i} className="att" title={`${a.name} · ${fmtSize(a.size)}`}>
                {a.url ? <img src={a.url} alt="" /> : <span className="att-icon">📄</span>}
                <span className="att-name">{a.name}</span>
                <button className="link" title="Remover" onClick={() => setAtts(atts.filter((_, j) => j !== i))}>
                  ×
                </button>
              </div>
            ))}
          </div>
        )}
        <textarea
          ref={ta}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={onKey}
          onPaste={(e) => {
            const files = [...e.clipboardData.files];
            if (files.length) {
              e.preventDefault();
              void addFiles(files);
            }
          }}
          placeholder={p.placeholder}
          disabled={p.disabled}
          rows={1}
        />
        <div className="bar">
          <input
            ref={picker}
            type="file"
            multiple
            hidden
            onChange={(e) => {
              const files = [...(e.target.files ?? [])];
              e.target.value = '';
              if (files.length) void addFiles(files);
            }}
          />
          {!compact && (
            <>
          <button className="icon" title="Anexar ficheiros (também podes colar uma imagem ou arrastar ficheiros)" disabled={p.disabled} onClick={() => picker.current?.click()}>
            +
          </button>
          <select className={p.options.mode === 'plan' ? 'plan' : ''} value={p.options.mode} onChange={(e) => p.setOptions({ ...p.options, mode: e.target.value as Mode })} title="Modo de permissões">
            <option value="bypassPermissions">Bypass permissions</option>
            <option value="readonly">Só leitura</option>
            <option value="plan">Plan mode</option>
          </select>
          {(p.codex || codexOn) && (
            <select
              className={'engine' + (codexOn ? ' codex' : '')}
              value={p.engine}
              disabled={p.engineFixed}
              onChange={(e) => p.setOptions({ ...p.options, engine: e.target.value === 'codex' ? 'codex' : 'claude' })}
              title={p.engineFixed ? 'O motor fica decidido no primeiro pedido da conversa. Para mudar, começa uma conversa nova.' : 'Quem conduz esta conversa nova: o Claude Code ou o Codex CLI do hub'}
            >
              <option value="claude">Claude</option>
              <option value="codex">Codex</option>
            </select>
          )}
          {codexOn ? (
            <>
              <select value={codexModel && p.options.codexModel ? p.options.codexModel : ''} onChange={(e) => setCodexModel(e.target.value)} title={codexModel?.description || 'Modelo do Codex (ou /model nome)'}>
                <option value="">{p.codex?.default ? `Modelo: omissão (${p.codex.default})` : 'Modelo: omissão'}</option>
                {codexModels.map((m) => (
                  <option key={m.slug} value={m.slug} title={m.description}>
                    {m.slug}
                  </option>
                ))}
              </select>
              <select value={codexEfforts.includes(p.options.codexEffort) ? p.options.codexEffort : ''} onChange={(e) => p.setOptions({ ...p.options, codexEffort: e.target.value })} title="Esforço (ou /effort nível): os que este modelo aceita">
                <option value="">{codexModel?.default_effort ? `Esforço: omissão (${codexModel.default_effort})` : 'Esforço: omissão'}</option>
                {codexEfforts.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            </>
          ) : (
            <>
              <select value={p.options.model} onChange={(e) => p.setOptions({ ...p.options, model: e.target.value })} title="Modelo (ou /model nome)">
                <option value="">{p.defaultModel ? `Modelo: omissão (${p.defaultModel})` : 'Modelo: omissão'}</option>
                {MODELS.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
                {customModel && <option value={p.options.model}>{p.options.model}</option>}
              </select>
              <select value={p.options.effort} onChange={(e) => p.setOptions({ ...p.options, effort: e.target.value })} title="Esforço (ou /effort nível)">
                <option value="">{p.defaultEffort ? `Esforço: omissão (${p.defaultEffort})` : 'Esforço: omissão'}</option>
                {EFFORTS.map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
              <label className={'wf' + (p.workflow ? ' on' : '')} title={'Com isto ligado, o próximo pedido desta conversa vira um plano: o COMPILOT planeia e audita, o Copilot implementa.' + (p.copilot ? '' : ' O Copilot CLI não está instalado nesta máquina.')}>
                <input type="checkbox" checked={p.workflow} onChange={(e) => p.setWorkflow(e.target.checked)} />
                Copilot executa
              </label>
            </>
          )}
            </>
          )}
          {(!compact || note !== '') && <span className="note">{note}</span>}
          <button
            className={'fold' + (compact && p.options.mode !== 'bypassPermissions' ? ' attn' : '')}
            title={compact ? `Mostrar as opções (${summary})` : 'Esconder as opções: fica só a caixa e o botão de enviar'}
            aria-expanded={!compact}
            onClick={() => setCompact(!compact)}
          >
            <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
              <path d={compact ? 'M6 15l6-6 6 6' : 'M6 9l6 6 6-6'} />
            </svg>
          </button>
          {p.busy && (
            <button className="send stop" title="Parar o pedido desta conversa" onClick={p.onCancel}>
              ■
            </button>
          )}
          {(!p.busy || draft.trim() !== '' || atts.length > 0) && (
            <button
              className="send"
              title={p.busy ? 'Enviar já (Enter): o COMPILOT lê na próxima pausa do pedido em curso' : 'Enviar (Enter)'}
              onClick={submit}
              disabled={p.disabled || (draft.trim() === '' && atts.length === 0)}
            >
              ↑
            </button>
          )}
        </div>
      </div>
    </div>
  );
}

// ---------------------------------------------------------------- definições

/** As secções das Definições: as de formulário partilham o «Guardar»; as outras são módulos. */
export type SettingsSection = 'ligacao' | 'conversas' | 'memoria' | 'memauto' | 'memrelay' | 'variaveis' | 'assessment' | 'planos' | 'seguranca' | 'aparencia' | 'atividade';
const SECTIONS: { key: SettingsSection; label: string; form: boolean }[] = [
  { key: 'ligacao', label: 'Ligação', form: true },
  { key: 'conversas', label: 'Conversas', form: true },
  { key: 'memoria', label: 'Memória', form: false },
  { key: 'memauto', label: 'Memória automática', form: true },
  { key: 'memrelay', label: 'Relay das memórias', form: false },
  { key: 'variaveis', label: 'Variáveis de ambiente', form: false },
  { key: 'assessment', label: 'Assessment', form: false },
  { key: 'planos', label: 'Planos', form: false },
  { key: 'seguranca', label: 'Segurança', form: true },
  { key: 'aparencia', label: 'Aparência', form: true },
  { key: 'atividade', label: 'Atividade', form: false },
];

function SettingsPage(props: {
  section: SettingsSection;
  onSection: (s: SettingsSection) => void;
  /** O conteúdo das secções que são módulos (Memória, Planos, Atividade). */
  live: Partial<Record<SettingsSection, ReactNode>>;
  /** Secções escondidas (por exemplo a Memória, num hub sem --memory). */
  hidden: SettingsSection[];
  /** Propostas da memória por rever. */
  pending: number;
  /** O botão que liga o modo administração (vive na aplicação). */
  adminControl: ReactNode;
  settings: PublicSettings;
  copilot: CopilotInfo;
  /** O hub, para as definições da memória automática (que vivem lá). */
  client: AgentClient | null;
  external: boolean;
  connected: boolean;
  codex: CodexInfo | null;
  onSave: (p: SettingsPatch) => Promise<void>;
  onClose: () => void;
}) {
  const s = props.settings;
  const sec = props.section;
  const isForm = SECTIONS.find((x) => x.key === sec)?.form ?? true;
  const [saved, setSaved] = useState(false);
  // Memória automática: lida do hub ao abrir; guardada lá ao carregar em Guardar.
  const [memInfo, setMemInfo] = useState<ExtractInfo | null>(null);
  const [memCfg, setMemCfg] = useState<ExtractConfig | null>(null);
  useEffect(() => {
    setMemInfo(null);
    setMemCfg(null);
    if (!props.client || !props.connected) return;
    let active = true;
    props.client
      .call<ExtractInfo>('memory.config.get')
      .then((i) => {
        if (!active) return;
        setMemInfo(i);
        setMemCfg(i.config);
      })
      .catch(() => {}); // hub sem memória, ou anterior à memória automática
    return () => { active = false; };
  }, [props.client, props.connected]);
  const [hubMode, setHubMode] = useState(s.hubMode);
  const [hubAddr, setHubAddr] = useState(s.hubAddr);
  const direct = hubMode === 'direct';
  const [relayUrl, setRelayUrl] = useState(s.relayUrl);
  const [relayRoom, setRelayRoom] = useState(s.relayRoom);
  const [relayToken, setRelayToken] = useState('');
  const [linkPassword, setLinkPassword] = useState('');
  const [roots, setRoots] = useState(s.roots);
  const [adminRoom, setAdminRoom] = useState(s.adminRoom);
  const [adminTarget, setAdminTarget] = useState(s.adminTarget);
  const [adminMinutes, setAdminMinutes] = useState(String(s.adminMinutes));
  const [serverRelay, setServerRelay] = useState(!!s.serverRelay);
  const [serverRoom, setServerRoom] = useState(s.serverRoom ?? '');
  const [instanceId, setInstanceId] = useState(s.instanceId);
  const [sessionPrefix, setSessionPrefix] = useState(s.sessionPrefix ?? '');
  const [machineName, setMachineName] = useState(s.machineName ?? '');
  const [machineShare, setMachineShare] = useState<MachineShare>(s.machineShare ?? 'read');
  const [machineVisible, setMachineVisible] = useState(s.machineVisible !== false);
  const [machineScreen, setMachineScreen] = useState(s.machineScreen === true);
  const [closeToTray, setCloseToTray] = useState(s.closeToTray !== false);
  const [openAtLogin, setOpenAtLogin] = useState(s.openAtLogin !== false);
  const [defaultModel, setDefaultModel] = useState(s.defaultModel ?? '');
  // «outro…»: um modelo escrito à mão (um id completo, por exemplo).
  const [otherModel, setOtherModel] = useState(() => !!s.defaultModel && !MODELS.includes(s.defaultModel));
  const [defaultEffort, setDefaultEffort] = useState(s.defaultEffort ?? '');
  const [executor, setExecutor] = useState<Executor>(s.executor === 'copilot' && !props.copilot.installed ? 'claude' : s.executor);
  // Bloqueio: a password só muda se se escrever uma nova (ou se se pedir para a tirar).
  const [lockCurrent, setLockCurrent] = useState('');
  const [lockNext, setLockNext] = useState('');
  const [lockRepeat, setLockRepeat] = useState('');
  const [lockRemove, setLockRemove] = useState(false);
  const [autoLock, setAutoLock] = useState(String(s.autoLockMinutes ?? 0));
  // Aparência. As imagens carregadas aqui só passam a valer ao guardar.
  const [windowTitle, setWindowTitle] = useState(s.windowTitle ?? '');
  const [appIcon, setAppIcon] = useState(s.appIcon || 'compilot');
  const [lockBackground, setLockBackground] = useState(s.lockBackground ?? '');
  const [lockHideForm, setLockHideForm] = useState(!!s.lockHideForm);
  const [notifySound, setNotifySound] = useState(s.notifySound ?? '');
  const [notifyOnlyAway, setNotifyOnlyAway] = useState(!!s.notifyOnlyAway);
  const [notifyVolume, setNotifyVolume] = useState(s.notifyVolume ?? 50);
  const [look, setLook] = useState<AppearanceInfo | null>(null);
  const [iconUploaded, setIconUploaded] = useState(''); // PNG (data URL) carregado nesta janela
  const [lockUrl, setLockUrl] = useState(''); // a imagem de fundo: a guardada ou a carregada agora
  const [lockUploaded, setLockUploaded] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');

  useEffect(() => {
    let url = '';
    let gone = false;
    api.getAppearance().then((a) => !gone && setLook(a), (err) => !gone && setError(cleanErr(err)));
    void api.getLockBackground().then((img) => {
      if (!img || gone) return;
      url = lockImageUrl(img);
      setLockUrl(url);
    });
    return () => {
      gone = true;
      if (url) URL.revokeObjectURL(url);
    };
  }, []);

  // O URL de uma imagem carregada agora é largado quando outra a substitui, ou ao fechar.
  useEffect(() => {
    if (!lockUploaded || !lockUrl) return;
    return () => URL.revokeObjectURL(lockUrl);
  }, [lockUploaded, lockUrl]);

  async function uploadIcon() {
    try {
      const png = await api.uploadIcon();
      if (!png) return;
      setIconUploaded(png);
      setAppIcon('custom');
    } catch (err) {
      setError(cleanErr(err));
    }
  }

  async function uploadLock() {
    try {
      const img = await api.uploadLockBackground();
      if (!img) return;
      setLockUrl(lockImageUrl(img));
      setLockUploaded(true);
      setLockBackground('custom');
    } catch (err) {
      setError(cleanErr(err));
    }
  }

  const customIcon = iconUploaded || look?.customIcon || '';
  const urlOk = /^wss?:\/\/[^\s/]+/i.test(relayUrl.trim());
  const relayReady = urlOk && (relayToken ? !!relayToken.trim() : s.hasToken);
  const instanceOk = /^[A-Za-z0-9-]{8,64}$/.test(instanceId.trim());

  async function addRoot() {
    const dir = await api.pickFolder();
    if (dir && !roots.includes(dir)) setRoots([...roots, dir]);
  }

  async function fromFile(set: (v: string) => void) {
    try {
      const v = await api.readSecretFile();
      if (v) set(v);
    } catch (err) {
      setError(cleanErr(err));
    }
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    const addressError = direct && hubAddressError(hubAddr);
    if (addressError) {
      setError(addressError);
      return;
    }
    if (direct && serverRelay && !relayReady) {
      setError('Preenche o endereço e o token do relay ou desmarca «Ligar o servidor ao relay».');
      return;
    }
    if (!urlOk && (!direct || relayUrl.trim())) {
      setError('O endereço do relay tem de começar por wss:// (ou ws://).');
      return;
    }
    if (!instanceOk) {
      setError('O código da instância tem de ter 8 a 64 letras, dígitos ou hífenes.');
      return;
    }
    const lockChange = lockRemove || lockNext !== '';
    if (lockChange && !lockRemove && lockNext.length < 4) {
      setError('A password de bloqueio tem de ter pelo menos 4 caracteres.');
      return;
    }
    if (lockChange && !lockRemove && lockNext !== lockRepeat) {
      setError('As duas passwords de bloqueio não são iguais.');
      return;
    }
    if (lockChange && s.hasLock && lockCurrent === '') {
      setError('Escreve a password de bloqueio atual para a mudar ou tirar.');
      return;
    }
    setSaving(true);
    setError('');
    try {
      if (memInfo && memCfg && props.client && JSON.stringify(memCfg) !== JSON.stringify(memInfo.config)) {
        try {
          const updated = await props.client.call<ExtractInfo>('memory.config.set', memCfg);
          setMemInfo(updated);
          setMemCfg(updated.config);
        } catch (err) {
          throw new Error('Memória automática: ' + cleanErr(err));
        }
      }
      if (lockChange) await api.setLockPassword(lockCurrent, lockRemove ? '' : lockNext);
      await props.onSave({
        autoLockMinutes: Number(autoLock) || 0,
        windowTitle,
        appIcon,
        appIconUploaded: appIcon === 'custom' && iconUploaded !== '' ? true : undefined,
        lockBackground,
        lockBackgroundUploaded: lockBackground === 'custom' && lockUploaded ? true : undefined,
        lockHideForm,
        notifySound,
        notifyOnlyAway,
        notifyVolume,
        instanceId: instanceId.trim(),
        sessionPrefix,
        machineName,
        machineShare,
        machineVisible,
        machineScreen,
        closeToTray,
        openAtLogin,
        defaultModel,
        defaultEffort,
        hubMode,
        hubAddr: hubAddr.trim(),
        relayUrl,
        relayRoom,
        adminRoom,
        adminTarget,
        adminMinutes: Number(adminMinutes) || 30,
        serverRelay,
        serverRoom,
        roots,
        executor,
        relayToken: relayToken || undefined,
        linkPassword: linkPassword || undefined,
      });
      setSaving(false);
      setSaved(true);
    } catch (err) {
      setError(cleanErr(err));
      setSaving(false);
    }
  }

  const show = (k: SettingsSection) => sec === k;
  return (
    <div className="settings-page">
      <nav className="settings-nav">
        <div className="settings-nav-head">Definições</div>
        {SECTIONS.filter((x) => !props.hidden.includes(x.key)).map((x) => (
          <button key={x.key} type="button" className={'settings-nav-item' + (x.key === sec ? ' active' : '')} onClick={() => props.onSection(x.key)}>
            {x.label}
            {x.key === 'memoria' && props.pending > 0 && <span className="nav-count">{props.pending}</span>}
          </button>
        ))}
        <div className="spacer" />
        <button type="button" className="settings-nav-item close" onClick={props.onClose}>
          ← Voltar às conversas
        </button>
      </nav>
      <div className={'settings-content' + (isForm || show('memrelay') ? '' : ' live')}>
        {show('memrelay') && (props.connected && props.client
          ? <MemoryRelaySettings client={props.client} />
          : <p className="hint">Liga-te ao hub para configurar o relay das memórias.</p>)}
        {!isForm && props.live[sec]}
        {/* O formulário fica montado nas outras secções, para não se perder o que ainda não foi guardado. */}
        <form className="modal settings-form" onSubmit={submit} onChange={() => setSaved(false)} hidden={!isForm}>
        <h2>{SECTIONS.find((x) => x.key === sec)?.label}</h2>

        {show('ligacao') && (
        <>
        <h3>Ligação ao hub</h3>
        <div className="row even" role="radiogroup" aria-label="Ligação ao hub">
          <label className="radio">
            <input type="radio" name="hubMode" checked={!direct} onChange={() => setHubMode('relay')} />
            Pelo relay
          </label>
          <label className="radio">
            <input type="radio" name="hubMode" checked={direct} onChange={() => setHubMode('direct')} />
            Direta (rede local)
          </label>
        </div>
        {direct && (
          <label>
            Endereço do hub
            <input value={hubAddr} onChange={(e) => setHubAddr(e.target.value)} placeholder="hub.local:5600" spellCheck={false} autoFocus />
          </label>
        )}
        <label>
          <span className="label-row">
            Password do link
            <button type="button" className="link" onClick={() => fromFile(setLinkPassword)}>
              ler de ficheiro…
            </button>
          </span>
          <input type="password" value={linkPassword} onChange={(e) => setLinkPassword(e.target.value)} placeholder={s.hasPassword ? 'guardada (deixar vazio para manter)' : 'por definir'} />
        </label>
        {direct && <p className="hint">A ligação continua cifrada. Os links de coworking só funcionam se o hub tiver relay.</p>}

        <h3>Relay{direct && ' (opcional)'}</h3>
        {direct && (
          <p className="hint">
            {relayReady
              ? 'O modo administração e o servidor desta máquina podem usar este relay.'
              : 'Se faltar o endereço ou o token, ficam indisponíveis o modo administração e a ligação do servidor desta máquina ao relay.'}
          </p>
        )}
        <label>
          Endereço do relay
          <input value={relayUrl} onChange={(e) => setRelayUrl(e.target.value)} placeholder="wss://relay.exemplo" spellCheck={false} autoFocus={!direct} />
        </label>
        <div className={direct ? undefined : 'row'}>
          {!direct && (
            <label>
              Sala
              <input value={relayRoom} onChange={(e) => setRelayRoom(e.target.value)} spellCheck={false} />
            </label>
          )}
          <label>
            <span className="label-row">
              Token do relay
              <button type="button" className="link" onClick={() => fromFile(setRelayToken)}>
                ler de ficheiro…
              </button>
            </span>
            <input type="password" value={relayToken} onChange={(e) => setRelayToken(e.target.value)} placeholder={s.hasToken ? 'guardado (deixar vazio para manter)' : 'por definir'} />
          </label>
        </div>
        {!s.canEncrypt && <p className="warn">O Windows não disponibilizou cifra: não é possível guardar o token nem a password.</p>}

        <h3>Instância</h3>
        <p className="hint">Os projetos e as conversas pertencem a este código. Outra máquina só os vê se tiver o mesmo: para partilhar, copia-o daqui para as Definições de lá. Mudar o código troca os projetos que aparecem; os anteriores continuam no hub, no código antigo.</p>
        <label>
          Código da instância
          <input value={instanceId} onChange={(e) => setInstanceId(e.target.value)} spellCheck={false} />
        </label>

        </>
        )}

        {show('conversas') && (
        <>
        <h3>Conversas</h3>
        <p className="hint">O prefixo vai à frente do título de cada conversa nova criada nesta máquina, para as distinguires na lista e, com o controlo remoto, na app do Claude e no claude.ai. As conversas que já existem não mudam; renomeia-as no cabeçalho.</p>
        <label>
          Prefixo do título
          <input value={sessionPrefix} onChange={(e) => setSessionPrefix(e.target.value)} placeholder="ex.: [WS] ou ALS ·" maxLength={40} spellCheck={false} />
        </label>

        <h3>Esta máquina</h3>
        <p className="hint">É com este nome que a máquina aparece no hub e na app móvel, que mostra as conversas de cada máquina e se ela está ligada. Vazio usa o prefixo das conversas e o nome na rede.</p>
        <label>
          Nome da máquina
          <input value={machineName} onChange={(e) => setMachineName(e.target.value)} placeholder={machineDisplayName('', sessionPrefix, s.hostName ?? '')} maxLength={MAX_MACHINE_NAME} spellCheck={false} />
        </label>
        <label className="check">
          <input type="checkbox" checked={closeToTray} onChange={(e) => setCloseToTray(e.target.checked)} />
          Ao fechar a janela, continuar a trabalhar junto ao relógio
        </label>
        <label className="check">
          <input type="checkbox" checked={openAtLogin} onChange={(e) => setOpenAtLogin(e.target.checked)} />
          Arrancar com o Windows, sem abrir a janela
        </label>
        <p className="hint">Com o COMPILOT a correr, as conversas (também as da app móvel) continuam a ter os ficheiros e os comandos desta máquina, e um pedido a meio não para quando fechas a janela. Para o fechar mesmo, usa «Sair» no ícone junto ao relógio. Com password de bloqueio, voltar a abrir a janela pede-a. O arranque é ao iniciares a sessão do Windows.</p>
        <label>
          Pedidos feitos noutros dispositivos
          <select value={machineShare} onChange={(e) => setMachineShare(e.target.value as MachineShare)}>
            <option value="">Não usam esta máquina</option>
            <option value="read">Podem ler os ficheiros desta máquina</option>
            <option value="write">Podem ler, alterar ficheiros e correr comandos</option>
          </select>
        </label>
        <p className="hint">Com o COMPILOT ligado ao hub, um pedido que faças na app móvel numa conversa desta máquina corre como se fosse feito aqui: na pasta do projeto, com as ferramentas desta máquina. Quem pode fazê-lo é quem tem a password do link e o código desta instância. Com esta máquina desligada, o pedido corre na mesma, sem os ficheiros dela.</p>
        <label className="check">
          <input type="checkbox" checked={machineVisible} onChange={(e) => setMachineVisible(e.target.checked)} />
          Aparecer na lista de máquinas de quem se liga ao hub com outra instância (leva o código desta instância)
        </label>
        <label className="check">
          <input type="checkbox" checked={machineScreen} onChange={(e) => setMachineScreen(e.target.checked)} />
          Deixar ver e controlar o ecrã desta máquina a partir da app móvel
        </label>
        <p className="hint">Para destravar à distância o que precisa de ti: uma autenticação, um diálogo à espera. Na app móvel, a máquina aparece em «Remote»: vês o ecrã principal e mexes o rato e o teclado. Não aparece nenhum aviso neste ecrã enquanto alguém vê; para o impedir, desliga esta opção. Pode fazê-lo quem tem a password do link e o código desta instância, e só com o COMPILOT a correr e ligado ao hub. O ecrã de bloqueio do Windows e as janelas de administrador ficam de fora. Só no Windows, por agora.</p>

        <h3>Modelo e esforço por omissão</h3>
        <p className="hint">Usados quando o compositor está em «omissão», nos pedidos, nos planos e no controlo remoto. Vazio deixa o Claude Code escolher. Escolher outro valor no compositor (ou /model, /effort) continua a mandar.</p>
        <div className="row even">
          <label>
            Modelo
            {/* Uma lista e não uma caixa com sugestões: essa só mostrava as que casavam com o que já lá estava escrito. */}
            <select
              value={otherModel ? OTHER_MODEL : defaultModel}
              onChange={(e) => {
                const other = e.target.value === OTHER_MODEL;
                setOtherModel(other);
                setDefaultModel(other ? '' : e.target.value);
              }}
            >
              <option value="">o do Claude Code</option>
              {MODELS.map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
              <option value={OTHER_MODEL}>outro…</option>
            </select>
            {otherModel && <input value={defaultModel} onChange={(e) => setDefaultModel(e.target.value)} placeholder="nome ou id do modelo" maxLength={64} spellCheck={false} autoFocus />}
          </label>
          <label>
            Esforço
            <select value={defaultEffort} onChange={(e) => setDefaultEffort(e.target.value)}>
              <option value="">o do Claude Code</option>
              {EFFORTS.map((m) => (
                <option key={m} value={m}>
                  {m}
                </option>
              ))}
            </select>
          </label>
        </div>

        </>
        )}

        {show('memauto') &&
          (memInfo && memCfg ? (
            <MemoryAutoSettings info={memInfo} value={memCfg} external={props.external} codex={props.codex} onChange={(c) => (setSaved(false), setMemCfg(c))} />
          ) : (
            <p className="hint">{props.connected ? 'O hub não tem a memória automática: tem de correr com --memory e --memory-extract.' : 'Liga-te ao hub para ver a memória automática.'}</p>
          ))}

        {show('seguranca') && (
        <>

        <h3>Bloqueio</h3>
        <p className="hint">
          Com uma password de bloqueio, o COMPILOT abre sempre bloqueado, e o botão «Bloquear» (Ctrl+L) tapa a janela até a escreveres. Os pedidos em curso e o controlo remoto continuam a trabalhar, por isso podes seguir no telemóvel com isto bloqueado. É uma proteção de ecrã: não cifra as conversas, e quem
          tiver acesso aos ficheiros desta conta do Windows não precisa dela.
        </p>
        {s.hasLock && (
          <label>
            Password de bloqueio atual
            <input type="password" value={lockCurrent} onChange={(e) => setLockCurrent(e.target.value)} placeholder="só para a mudar ou tirar" autoComplete="off" />
          </label>
        )}
        {!lockRemove && (
          <div className="row even">
            <label>
              {s.hasLock ? 'Nova password de bloqueio' : 'Password de bloqueio'}
              <input type="password" value={lockNext} onChange={(e) => setLockNext(e.target.value)} placeholder={s.hasLock ? 'deixar vazio para manter' : 'por definir'} autoComplete="new-password" maxLength={256} />
            </label>
            <label>
              Repetir
              <input type="password" value={lockRepeat} onChange={(e) => setLockRepeat(e.target.value)} autoComplete="new-password" maxLength={256} />
            </label>
          </div>
        )}
        <div className="row even">
          <label>
            Bloquear sozinho
            <select value={autoLock} onChange={(e) => setAutoLock(e.target.value)} disabled={!s.hasLock && lockNext === ''} title="Conta o tempo sem ninguém mexer no computador. Também bloqueia quando o Windows é bloqueado.">
              <option value="0">nunca</option>
              {[1, 5, 15, 30, 60].map((m) => (
                <option key={m} value={m}>
                  {m === 60 ? 'ao fim de 1 hora parado' : `ao fim de ${m} min parado`}
                </option>
              ))}
            </select>
          </label>
          {s.hasLock && (
            <label className="check">
              <input type="checkbox" checked={lockRemove} onChange={(e) => setLockRemove(e.target.checked)} />
              Tirar a password de bloqueio
            </label>
          )}
        </div>

        </>
        )}

        {show('aparencia') && (
        <>
        <h3>Aparência</h3>
        <p className="hint">O título e o ícone valem para as janelas do COMPILOT e para o ícone ao pé do relógio. O fundo é o do ecrã de bloqueio.</p>
        <label>
          Título da janela
          <input value={windowTitle} onChange={(e) => setWindowTitle(e.target.value)} placeholder="COMPILOT" maxLength={60} spellCheck={false} />
        </label>
        <div className="label-row look-label">
          <span>Ícone</span>
          <button type="button" className="link" onClick={uploadIcon}>
            carregar imagem…
          </button>
        </div>
        <div className="look-grid" role="radiogroup" aria-label="Ícone">
          {(look?.icons ?? []).map((i) => (
            <button key={i.id} type="button" role="radio" aria-checked={appIcon === i.id} className={'look-pick' + (appIcon === i.id ? ' on' : '')} onClick={() => setAppIcon(i.id)} title={i.label}>
              <img src={i.dataUrl} alt="" />
            </button>
          ))}
          {customIcon && (
            <button type="button" role="radio" aria-checked={appIcon === 'custom'} className={'look-pick' + (appIcon === 'custom' ? ' on' : '')} onClick={() => setAppIcon('custom')} title="A imagem carregada">
              <img src={customIcon} alt="" />
            </button>
          )}
        </div>
        <div className="label-row look-label">
          <span>Fundo do ecrã de bloqueio</span>
          <button type="button" className="link" onClick={uploadLock}>
            carregar imagem…
          </button>
        </div>
        <div className="look-grid" role="radiogroup" aria-label="Fundo do ecrã de bloqueio">
          {[{ id: '', label: 'O do tema' }, ...LOCK_BACKGROUNDS, ...(lockUrl ? [{ id: 'custom', label: 'A imagem carregada' }] : [])].map((b) => (
            <button key={b.id || 'tema'} type="button" role="radio" aria-checked={lockBackground === b.id} className={'look-pick wide' + (lockBackground === b.id ? ' on' : '')} onClick={() => setLockBackground(b.id)} title={b.label}>
              <span className="look-swatch" style={lockBackgroundStyle(b.id, lockUrl)} />
            </button>
          ))}
        </div>
        <label className="check">
          <input type="checkbox" checked={lockHideForm} onChange={(e) => setLockHideForm(e.target.checked)} />
          Esconder a caixa da password: aparece com {LOCK_REVEAL_CLICKS} cliques seguidos no fundo
        </label>

        <h3>Aviso sonoro</h3>
        <p className="hint">Um som curto quando um pedido é respondido, nesta máquina. Experimenta o som e o volume antes de guardar.</p>
        <div className="row even">
          <label>
            Som
            <span className="label-row notify-pick">
              <select value={notifySound} onChange={(e) => setNotifySound(e.target.value)}>
                <option value="">nenhum</option>
                {NOTIFY_SOUNDS.map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.label}
                  </option>
                ))}
              </select>
              <button type="button" className="link" disabled={!notifySound} onClick={() => playNotifySound(notifySound, notifyVolume)}>
                ouvir
              </button>
            </span>
          </label>
          <label>
            Volume <span className="muted">{notifyVolume}%</span>
            <input
              type="range"
              className="notify-volume"
              min={1}
              max={100}
              value={notifyVolume}
              disabled={!notifySound}
              onChange={(e) => setNotifyVolume(Number(e.target.value))}
              // Toca ao largar (rato ou teclado), não a cada passo.
              onPointerUp={(e) => playNotifySound(notifySound, Number(e.currentTarget.value))}
              onKeyUp={(e) => /^(Arrow|Page|Home|End)/.test(e.key) && playNotifySound(notifySound, Number(e.currentTarget.value))}
            />
          </label>
        </div>
        <label className="check">
          <input type="checkbox" checked={notifyOnlyAway} disabled={!notifySound} onChange={(e) => setNotifyOnlyAway(e.target.checked)} />
          Só com o COMPILOT em segundo plano
        </label>

        </>
        )}

        {show('conversas') && (
        <>
        <h3>Pastas de projeto nesta máquina</h3>
        <p className="hint">São pontos de partida, não limites: a primeira é a pasta por omissão de um projeto, e escolhes a de cada projeto no cabeçalho da conversa. A partir dela o COMPILOT pode ir a qualquer pasta desta máquina. Em «Bypass permissions» pode alterar ficheiros e correr comandos; em «Só leitura» e «Plan mode» só lê.</p>
        <ul className="roots">
          {roots.map((r) => (
            <li key={r}>
              <span>{r}</span>
              <button type="button" className="link" onClick={() => setRoots(roots.filter((x) => x !== r))}>
                remover
              </button>
            </li>
          ))}
          {roots.length === 0 && <li className="muted">Nenhuma pasta.</li>}
        </ul>
        <button type="button" className="secondary" onClick={addRoot}>
          Adicionar pasta…
        </button>

        <h3>Quem escreve o código</h3>
        <p className="hint">Omissão dos planos. O COMPILOT planeia e audita sempre; podes mudar o executor por projeto, por plano, por tarefa e por conversa.</p>
        <label className="radio">
          <input type="radio" checked={executor === 'claude'} onChange={() => setExecutor('claude')} />
          COMPILOT (tudo com o COMPILOT, sem Copilot)
        </label>
        <label className={'radio' + (props.copilot.installed ? '' : ' disabled')}>
          <input type="radio" checked={executor === 'copilot'} disabled={!props.copilot.installed} onChange={() => setExecutor('copilot')} />
          Copilot {props.copilot.installed ? <span className="muted">({props.copilot.version})</span> : <span className="muted">(não instalado nesta máquina)</span>}
        </label>

        </>
        )}

        {show('ligacao') && (
        <>
        <h3>Modo administração</h3>
        {props.adminControl}
        <p className="hint">Deixa o controller desta máquina alcançável pelo relay. Só liga quando carregares no botão, e desliga sozinho ao fim do prazo.</p>
        <div className="row three">
          <label>
            Sala
            <input value={adminRoom} onChange={(e) => setAdminRoom(e.target.value)} spellCheck={false} />
          </label>
          <label>
            Controller local
            <input value={adminTarget} onChange={(e) => setAdminTarget(e.target.value)} spellCheck={false} />
          </label>
          <label>
            Prazo (min)
            <input type="number" min={1} max={240} value={adminMinutes} onChange={(e) => setAdminMinutes(e.target.value)} />
          </label>
        </div>

        <h3>Servidor desta máquina</h3>
        {s.serverSealed ? (
          <p className="hint">
            O controller desta máquina é selado: traz o relay dele dentro do executável. Ligado aqui, passa a usar o relay de cima, que lhe é entregue cifrado em <code>{s.serverRelayFile}</code> (só o servidor o abre) e muda em segundos. O ficheiro só fica a existir se o relay for diferente do do executável; desligado, o servidor volta ao do executável.
          </p>
        ) : (
          <p className="hint">
            Liga o controller desta máquina ao relay de cima, de forma permanente e sem passar pelo COMPILOT: continua ligado com o COMPILOT fechado. O servidor lê o endereço, a sala e o token de <code>{s.serverRelayFile}</code> e muda de relay sozinho, em segundos, quando os mudares aqui.
          </p>
        )}
        {!s.serverRelayReady && (
          <p className="warn">Não consigo escrever nesse ficheiro: o controller-server desta máquina tem de ser instalado (ou reinstalado) com o install-server.ps1 atual, para esta conta.</p>
        )}
        <div className="row">
          <label className="check">
            <input type="checkbox" checked={serverRelay} disabled={!serverRelay && (!s.serverRelayReady || (direct && !relayReady))} onChange={(e) => setServerRelay(e.target.checked)} />
            Ligar o servidor ao relay
          </label>
          <label>
            Sala do servidor
            <input value={serverRoom} onChange={(e) => setServerRoom(e.target.value)} placeholder={s.serverRoomDefault} disabled={!serverRelay} spellCheck={false} />
          </label>
        </div>

        </>
        )}

        <div className="actions">
          {error ? (
            <span className="hint warn" role="alert">{error}</span>
          ) : (
            <span className="hint">{saved ? 'Guardado.' : 'O relay das memórias guarda-se à parte. Mudar a ligação, o relay das salas, a instância, os segredos ou o modo administração reinicia o agent e desliga do hub.'}</span>
          )}
          <button type="submit" disabled={saving}>
            {saving ? 'A guardar…' : 'Guardar'}
          </button>
        </div>
      </form>
      </div>
    </div>
  );
}

// ---------------------------------------------------------------- aplicação

function fmtWhen(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '';
  const today = new Date();
  const sameDay = d.toDateString() === today.toDateString();
  return sameDay ? d.toLocaleTimeString('pt-PT', { hour: '2-digit', minute: '2-digit' }) : d.toLocaleDateString('pt-PT', { day: '2-digit', month: 'short' });
}

/** Pedido à espera de vez numa conversa; leva as opções do momento em que foi escrito. */
interface Queued {
  id: number;
  prompt: string;
  atts: Att[];
  fork: string | null;
  workflow: boolean;
  options: ChatOptions;
  folder: string;
  /** O motor da conversa a que o pedido vai. */
  engine: Engine;
}

/** Estado de uma conversa nesta janela. */
interface Chat {
  project: string;
  title: string; // para a lista, enquanto o hub ainda não a conhece
  msgs: Msg[];
  busy: boolean;
  hubSession: string | null; // a sessão do hub com o pedido em curso (para o Parar)
  queue: Queued[];
  /** O pedido em curso aceita mensagens a meio (chat normal; um plano não). */
  canInject: boolean;
  /** Mensagem a caminho do pedido em curso (id do Queued), à espera da resposta do hub. */
  injecting: number | null;
  /** O motor da conversa, enquanto o hub ainda não a tem na lista. */
  engine?: Engine;
  /** Controlo remoto ligado: o link da conversa no claude.ai. */
  remoteUrl?: string;
  /** O pedido em curso veio do telemóvel (ou do claude.ai), não desta janela. */
  remoteTurn?: boolean;
  /** Agentes lançados nesta conversa desde que a janela abriu (não vêm no histórico do hub). */
  agents: AgentRun[];
  /** Numa conversa nova: os projetos cuja memória ela vai ler (ausente = os do projeto). */
  memoryFrom?: string[];
}

const NO_MSGS: Msg[] = [];
const NO_AGENTS: AgentRun[] = [];
let keySeq = 0;
/** Chave provisória de uma conversa que ainda não tem id no hub. */
const newKey = () => `~${++keySeq}`;
const isTemp = (k: string) => k.startsWith('~');
const newChat = (project: string, title = ''): Chat => ({ project, title, msgs: [], busy: false, hubSession: null, queue: [], canInject: false, injecting: null, agents: [] });

/** Desfaz splitForInject (o hub recusou): o que entretanto chegou volta à resposta anterior. */
function unsplitInject(msgs: Msg[], shown: Msg): Msg[] {
  const at = msgs.lastIndexOf(shown);
  if (at < 1 || msgs[at - 1].role !== 'assistant') return msgs.filter((m) => m !== shown);
  const prev = msgs[at - 1];
  const next = msgs[at + 1];
  const merged: Msg = next?.role === 'assistant' ? { ...prev, parts: [...prev.parts, ...next.parts], streaming: next.streaming, error: next.error } : prev;
  return [...msgs.slice(0, at - 1), merged, ...msgs.slice(next?.role === 'assistant' ? at + 2 : at + 1)];
}
/** O texto de uma mensagem, sem as ferramentas. */
const replyText = (m?: Msg) => (m?.parts ?? []).map((p) => (p.kind === 'text' ? p.text : '')).join('').trim();
const short = (t: string, n = 60) => (t.length > n ? t.slice(0, n) + '…' : t);

/** Mensagens desenhadas de cada vez numa conversa longa. */
const PAGE = 40;

/** Tipo de dados de uma conversa arrastada no painel (para a mover de projeto). */
const DRAG_SESSION = 'application/x-compilot-session';

// Ícones (traço, herdam a cor do texto).
function Svg({ children, size = 14 }: { children: ReactNode; size?: number }) {
  return (
    <svg className="ico" width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={2} strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      {children}
    </svg>
  );
}
const IconPhone = () => (
  <Svg>
    <rect x="6" y="2" width="12" height="20" rx="2.5" />
    <path d="M11 18h2" />
  </Svg>
);
const IconFork = () => (
  <Svg>
    <circle cx="6" cy="5" r="2" />
    <circle cx="18" cy="5" r="2" />
    <circle cx="12" cy="19" r="2" />
    <path d="M6 7v2a3 3 0 0 0 3 3h6a3 3 0 0 0 3-3V7M12 12v5" />
  </Svg>
);
const IconChevron = () => (
  <Svg>
    <path d="m6 9 6 6 6-6" />
  </Svg>
);
const IconExternal = () => (
  <Svg>
    <path d="M14 4h6v6" />
    <path d="M20 4l-9 9" />
    <path d="M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />
  </Svg>
);
const IconCopy = () => (
  <Svg>
    <rect x="9" y="9" width="11" height="11" rx="2" />
    <path d="M5 15V5a1 1 0 0 1 1-1h10" />
  </Svg>
);
const IconPencil = () => (
  <Svg>
    <path d="M4 20h4L19 9l-4-4L4 16v4z" />
    <path d="M13.5 6.5l4 4" />
  </Svg>
);
const IconMove = () => (
  <Svg>
    <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
    <path d="M10 13h6" />
    <path d="M13.5 10.5L16 13l-2.5 2.5" />
  </Svg>
);
const IconSidebar = () => (
  <Svg size={16}>
    <rect x="3" y="4" width="18" height="16" rx="2" />
    <path d="M9 4v16" />
  </Svg>
);
const IconPlus = () => (
  <Svg size={16}>
    <path d="M12 5v14M5 12h14" />
  </Svg>
);
const IconCheck = () => (
  <Svg size={16}>
    <circle cx="12" cy="12" r="9" />
    <path d="M8 12.5l2.5 2.5L16 9.5" />
  </Svg>
);
const IconAlert = () => (
  <Svg size={16}>
    <circle cx="12" cy="12" r="9" />
    <path d="M12 7.5v5.5" />
    <path d="M12 16.5h.01" />
  </Svg>
);

function coworkLabel(shares: Share[]): string {
  const n = shares.reduce((t, s) => t + s.guests.length, 0);
  return n > 0 ? `Coworking · ${n}` : 'Coworking';
}

function FolderSelect({ folder, choices, onChange }: { folder: string; choices: string[]; onChange: (dir: string) => void }) {
  const label = useRef<HTMLSpanElement>(null);
  const [path, setPath] = useState(folder);
  useLayoutEffect(() => {
    const el = label.current!;
    const ctx = document.createElement('canvas').getContext('2d')!;
    const style = getComputedStyle(el);
    ctx.font = `${style.fontSize} ${style.fontFamily}`;
    const fit = () => {
      const width = el.getBoundingClientRect().width;
      setPath(shortPath(folder, text => ctx.measureText(text).width <= width));
    };
    fit();
    const observer = new ResizeObserver(fit);
    observer.observe(el);
    return () => observer.disconnect();
  }, [folder]);
  return (
    <span className="folder-select">
      <span ref={label} aria-hidden="true">{path}</span>
      <IconChevron />
      <select aria-label="Pasta do projeto" title={folder} value={folder} onChange={(e) => onChange(e.target.value)}>
        {choices.map(r => <option key={r} value={r}>{r}</option>)}
      </select>
    </span>
  );
}

function App() {
  const [settings, setSettings] = useState<PublicSettings | null>(null);
  // Lido no fim dos pedidos, que podem ter começado antes de as Definições mudarem.
  const settingsRef = useRef(settings);
  settingsRef.current = settings;

  // Conta as propostas em «Por rever» (definida mais abaixo, com o cliente).
  const refreshPending = useRef<() => void>(() => {});

  // Conversas com uma resposta que ainda não se viu: ponto verde na lista, que sobe ao projeto.
  const [unseen, setUnseenState] = useState<Unseen>(() => parseUnseen(localStorage.getItem('compilot.unseen')));
  const setUnseen = useCallback((fn: (u: Unseen) => Unseen) => {
    setUnseenState((u) => {
      const next = fn(u);
      if (next !== u) {
        try {
          localStorage.setItem('compilot.unseen', JSON.stringify(next));
        } catch {
          // sem espaço para guardar: a marca vale até fechar a janela
        }
      }
      return next;
    });
  }, []);

  /** O pedido da conversa key foi respondido: fica por ver se ela não estiver à frente, e toca o aviso, se estiver ligado nas Definições. */
  function answered(key: string, pid: string) {
    // Uma conversa que não chegou a ganhar id no hub não fica na lista: não há onde pôr o ponto.
    if (!isTemp(key)) setUnseen((u) => markUnseen(u, key, pid, viewKeyRef.current === key && document.hasFocus()));
    refreshPending.current();
    const st = settingsRef.current;
    if (!st?.notifySound) return;
    if (st.notifyOnlyAway && document.hasFocus()) return;
    playNotifySound(st.notifySound, st.notifyVolume);
  }
  const [agent, setAgent] = useState<AgentState>({ running: false });
  const [copilot, setCopilot] = useState<CopilotInfo>({ installed: false });
  const [client, setClient] = useState<AgentClient | null>(null);
  const [link, setLink] = useState<LinkStatus>({ connected: false, target: '' });
  const [admin, setAdmin] = useState<AdminStatus>({ available: false, active: false });
  const [connecting, setConnecting] = useState(false);
  const [adminBusy, setAdminBusy] = useState(false);
  const [projects, setProjects] = useState<Project[]>([]);
  const [projectId, setProjectId] = useState<string | null>(null);
  const [lists, setLists] = useState<ProjectSessions>(() => new Map());
  const sessions = (projectId && lists.get(projectId)) || [];
  const [expanded, setExpanded] = useState(() => new Set<string>());
  const expandedRef = useRef(expanded);
  expandedRef.current = expanded;
  const expandedInstance = useRef('');
  const instanceId = settings?.instanceId;
  useEffect(() => {
    if (!expandedInstance.current) return;
    try {
      localStorage.setItem('compilot.expanded.' + expandedInstance.current, JSON.stringify([...expanded]));
    } catch {
      /* sem armazenamento: vale só nesta sessão */
    }
  }, [expanded]);
  const [sessionId, setSessionId] = useState<string | null>(null);
  const [filesSession, setFilesSession] = useState<string | null>(null);
  const [draftKey, setDraftKey] = useState(newKey); // conversa nova (ou fork) ainda sem id no hub
  const [loadingHistory, setLoadingHistory] = useState(false);
  // Cada conversa guarda as suas mensagens, se tem um pedido a correr e a fila.
  // Vive num ref (os pedidos escrevem nele mesmo com outra conversa aberta);
  // chatsVer só serve para redesenhar.
  const chats = useRef(new Map<string, Chat>());
  const [, setChatsVer] = useState(0);
  const [options, setOptionsState] = useState<ChatOptions>(loadOptions);
  const [forkOf, setForkOf] = useState<string | null>(null); // conversa de origem do próximo pedido
  const [newProject, setNewProject] = useState<{ links: string[]; external: ExternalPicks } | null>(null);
  // Aviso no canto: vermelho só para erros; o resto é informação.
  const [toast, setToastState] = useState<{ text: string; kind: 'error' | 'info' } | null>(null);
  const setToast = useCallback((text: string | null, kind: 'error' | 'info' = 'error') => setToastState(text ? { text, kind } : null), []);
  const note = useCallback((text: string) => setToast(text, 'info'), [setToast]);
  const [renaming, setRenaming] = useState<{ id: string; title: string; side: boolean } | null>(null); // a conversa cujo nome se está a editar
  const [renamingProject, setRenamingProject] = useState<string | null>(null); // id do projeto a renomear
  const [showMove, setShowMove] = useState(false);
  const [dropOn, setDropOn] = useState<string | null>(null); // projeto por baixo de uma conversa arrastada
  const dragged = useRef<Session | null>(null);
  // Painel dos projetos e conversas: recolhe-se (Ctrl+B) e fica assim entre arranques.
  const [sideOpen, setSideOpen] = useState(() => localStorage.getItem('compilot.side') !== 'closed');
  const setSide = useCallback((open: boolean) => {
    localStorage.setItem('compilot.side', open ? 'open' : 'closed');
    setSideOpen(open);
  }, []);
  const sideOpenRef = useRef(sideOpen);
  sideOpenRef.current = sideOpen;
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.ctrlKey && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'b') {
        e.preventDefault();
        setSide(!sideOpenRef.current);
      }
      if (e.ctrlKey && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 'l') {
        e.preventDefault();
        lockRef.current();
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [setSide]);
  // As Definições ocupam a área das conversas; null = conversas à vista.
  const [settingsAt, setSettingsAt] = useState<SettingsSection | null>(null);
  /** Bloqueia a janela; sem password definida, leva às Definições para a criar. */
  function lockNow() {
    if (!settings || settings.locked) return;
    if (!settings.hasLock) {
      note('Define primeiro a password de bloqueio, nas Definições.');
      setSettingsAt('seguranca');
      return;
    }
    api.lock().then(setSettings).catch(fail);
  }
  const lockRef = useRef(lockNow);
  lockRef.current = lockNow;
  const [log, setLog] = useState<string[]>([]);
  const [now, setNow] = useState(Date.now());
  const review = useMemoryReview(client, link.connected);
  const memPending = review.pending.length;
  const [memStart, setMemStart] = useState(0); // muda a cada clique em «Por rever»: a memória abre aí
  const externalClient = review.external ? client : null;
  const memEnabled = review.enabled;
  const [folders, setFolders] = useState<Record<string, string>>(() => {
    try {
      const o = JSON.parse(localStorage.getItem('compilot.folders') ?? '{}');
      return o && typeof o === 'object' ? o : {};
    } catch {
      return {};
    }
  });
  const [focusPlan, setFocusPlan] =useState<{ root: string; id: string } | null>(null);
  const [workflows, setWorkflows] = useState<Record<string, boolean>>(loadWorkflows); // conversas com o Copilot como executor
  const planSubs = useRef(new Set<(name: string, data: any) => void>());
  const subscribePlans = useCallback((fn: (name: string, data: any) => void) => {
    planSubs.current.add(fn);
    return () => void planSubs.current.delete(fn);
  }, []);

  const view = useRef(0); // muda sempre que o utilizador troca de conversa
  const projectRef = useRef<string | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  projectRef.current = projectId;
  const viewKey = sessionId ?? draftKey;
  const viewKeyRef = useRef(viewKey);
  viewKeyRef.current = viewKey;
  const current = chats.current.get(viewKey);
  const messages = current?.msgs ?? NO_MSGS;
  // A conversa aberta, com a janela à frente, está vista.
  useEffect(() => {
    const see = () => {
      if (document.hasFocus()) setUnseen((u) => clearUnseen(u, viewKeyRef.current));
    };
    see();
    window.addEventListener('focus', see);
    return () => window.removeEventListener('focus', see);
  }, [viewKey, setUnseen]);
  // Numa conversa longa só se desenham as últimas mensagens: desenhá-las todas
  // de uma vez prendia a janela (nem as teclas entravam). As anteriores vêm a pedido.
  // O número fica preso à conversa: ao trocar volta logo a PAGE, já no primeiro desenho.
  const [shownFor, setShownFor] = useState({ key: viewKey, n: PAGE });
  const shown = shownFor.key === viewKey ? shownFor.n : PAGE;
  const showMore = () => setShownFor({ key: viewKey, n: shown + PAGE });
  const hidden = Math.max(0, messages.length - shown);
  const busy = !!current?.busy;

  const patchChat = useCallback((key: string, fn: (c: Chat) => Chat) => {
    const c = chats.current.get(key);
    if (!c) return;
    const next = fn(c);
    if (next === c) return; // nada mudou: não redesenha
    chats.current.set(key, next);
    setChatsVer((n) => n + 1);
  }, []);

  const fail = useCallback((e: unknown) => setToast(errText(e)), [setToast]);
  const clientRef = useRef<AgentClient | null>(null);
  clientRef.current = client;

  // As imagens das conversas: cada uma vem do hub uma vez e fica até a app fechar.
  // Um erro não fica guardado, para o «Tentar outra vez» pedir de novo.
  const [loadImage] = useState(
    () =>
      imageCache((image) => {
        const c = clientRef.current;
        if (!c) throw new Error('Sem ligação ao hub.');
        return fetchImage(c, image);
      }).load,
  );

  // Artefactos: a cópia vem do hub e abre numa janela sem rede.
  const openArtifact = useCallback(
    async (url: string, opts: { refetch?: boolean } = {}) => {
      const c = clientRef.current;
      if (!c) return fail(new Error('Sem ligação ao agent local.'));
      type Files = { id: string; cached: boolean; fetch?: boolean; artifact?: { id: string; url: string; title?: string; source: string; files: { path: string; size: number }[] } };
      try {
        let r = await c.call<Files>('artifact.files', { url });
        const wantFetch = !r.cached || opts.refetch;
        if (wantFetch) {
          if (!r.cached && !r.fetch) throw new Error('O hub não tem cópia deste artefacto e não está configurado para o ir buscar (--artifacts).');
          const why = r.cached ? 'Buscar de novo a versão atual ao claude.ai?' : 'O hub não tem cópia deste artefacto (não foi publicado por aqui).\n\nBuscá-lo ao claude.ai?';
          if (!window.confirm(`${why}\n\nÉ um pedido curto ao Claude (modelo Haiku), feito no hub. Depois fica guardado e abrir não gasta nada.`)) return;
          note('A buscar o artefacto ao claude.ai pelo hub…');
          r = await c.call<Files>('artifact.fetch', { url });
          setToast(null);
        }
        const a = r.artifact;
        if (!a) throw new Error('O hub não devolveu a cópia.');
        const files = [];
        for (const f of a.files) {
          const d = await c.call<{ media_type: string; data: string }>('artifact.file', { id: a.id, path: f.path });
          files.push({ path: f.path, mediaType: d.media_type, data: d.data });
        }
        await api.showArtifact({ id: a.id, url: a.url, title: a.title ?? '', source: a.source, files });
      } catch (e) {
        fail(e);
      }
    },
    [fail, note, setToast],
  );

  useEffect(() => {
    const offOpen = api.onArtifactOpen((url) => void openArtifact(url));
    const offRefresh = api.onArtifactRefresh((url) => {
      // Uma cópia buscada ao claude.ai só se atualiza buscando de novo; uma
      // publicada por aqui já é atualizada pelo hub quando o Claude republica.
      void (async () => {
        const c = clientRef.current;
        const r = c ? await c.call<{ artifact?: { source: string } }>('artifact.files', { url }).catch(() => null) : null;
        void openArtifact(url, { refetch: r?.artifact?.source === 'fetch' });
      })();
    });
    return () => {
      offOpen();
      offRefresh();
    };
  }, [openArtifact]);

  // Estado inicial e eventos do processo principal.
  useEffect(() => {
    api.getSettings().then(setSettings).catch(fail);
    api.getAgent().then(setAgent).catch(fail);
    api.getCopilot().then(setCopilot).catch(() => {});
    api.getLog().then(setLog).catch(() => {});
    const offA = api.onAgent((a) => {
      setAgent(a);
      api.getSettings().then(setSettings).catch(() => {}); // o agent reinicia quando as definições mudam
    });
    const offL = api.onLog((line) => setLog((l) => (l.length >= 500 ? [...l.slice(-499), line] : [...l, line])));
    const offLock = api.onLock(setSettings); // bloqueio automático, decidido no processo principal
    const tick = setInterval(() => setNow(Date.now()), 20000);
    return () => {
      offA();
      offL();
      offLock();
      clearInterval(tick);
    };
  }, [fail]);

  useEffect(() => {
    if (!toast) return;
    const t = setTimeout(() => setToast(null), 9000);
    return () => clearTimeout(t);
  }, [toast]);

  // WebSocket local até ao agent (127.0.0.1). Isto não é a ligação ao hub.
  useEffect(() => {
    setLink({ connected: false, target: '' });
    setAdmin({ available: false, active: false });
    if (!agent.running || !agent.url || !agent.token) {
      setClient(null);
      return;
    }
    let cancelled = false;
    let mine: AgentClient | null = null;
    AgentClient.connect(agent.url, agent.token)
      .then((c) => {
        if (cancelled) return c.close();
        mine = c;
        c.onEvent = (name, data) => {
          if (name === 'link.status') setLink(data);
          else if (name === 'admin.status') setAdmin(data);
          else for (const fn of planSubs.current) fn(name, data);
        };
        c.onClose = () => {
          setClient(null);
          setLink((l) => ({ ...l, connected: false, reconnecting: false }));
        };
        setClient(c);
      })
      .catch(fail);
    return () => {
      cancelled = true;
      mine?.close();
      setClient(null);
    };
  }, [agent.running, agent.url, agent.token, fail]);

  const connected = !!client && link.connected;
  const usage = useSessionUsage(client, sessionId, connected && !settingsAt);
  const connectedRef = useRef(connected);
  connectedRef.current = connected;
  // Quem espera pela ligação ao hub (os pedidos que continuam lá depois de ela
  // cair). A época muda de cada vez que a ligação cai ou volta.
  const linkEpoch = useRef(0);
  const linkWaiters = useRef<(() => void)[]>([]);
  useEffect(() => {
    linkEpoch.current++;
    if (connected) for (const wake of linkWaiters.current.splice(0)) wake();
  }, [connected]);
  const untilConnected = () => (connectedRef.current ? Promise.resolve() : new Promise<void>((r) => linkWaiters.current.push(r)));
  /** O pedido falhou porque a ligação ao hub caiu (e não por um erro dele)? */
  async function linkDropped(epoch: number, e: unknown): Promise<boolean> {
    if (/ligação fechada|sem ligação ao hub|ligação ao agent local/i.test(errText(e))) return true;
    await sleep(1500); // o estado da ligação chega por outro caminho
    return linkEpoch.current !== epoch || !connectedRef.current;
  }
  // O que ficou na fila sem ligação segue quando ela volta.
  useEffect(() => {
    if (connected) drain();
  }, [connected]);

  // Cada projeto pode ter consultas em simultâneo. Só a mais recente atualiza a lista.
  const listRequests = useRef(new Map<string, symbol>());
  const syncRemoteRef = useRef<(pid: string, ss: Session[]) => void>(() => {});
  const syncRunningRef = useRef<(pid: string, ss: Session[]) => void>(() => {});
  const loadSessions = useCallback((pid: string, remoteOnly = false) => {
    const c = clientRef.current;
    if (!c || !connectedRef.current) return;
    if (remoteOnly && listRequests.current.has(pid)) return;
    const request = Symbol();
    listRequests.current.set(pid, request);
    c.call<Session[]>('session.list', { project: pid })
      .then((ss) => {
        if (listRequests.current.get(pid) !== request || clientRef.current !== c || !connectedRef.current) return;
        if (!remoteOnly) setLists(prev => new Map(prev).set(pid, ss ?? []));
        syncRemoteRef.current(pid, ss ?? []);
        if (!remoteOnly) syncRunningRef.current(pid, ss ?? []);
      })
      .catch(e => {
        if (!remoteOnly && listRequests.current.get(pid) === request) fail(e);
      })
      .finally(() => {
        if (listRequests.current.get(pid) === request) listRequests.current.delete(pid);
      });
  }, [fail]);

  function sessionChanged(pid: string, sid: string, changes: Partial<Session>) {
    setLists(prev => patchSession(prev, pid, sid, changes));
    // Uma lista pedida antes da alteração ainda pode trazer o nome ou a memória antigos.
    if (listRequests.current.has(pid)) loadSessions(pid);
  }

  function expandProject(pid: string) {
    if (expandedRef.current.has(pid)) return;
    setExpanded(ids => withExpanded(ids, pid, true));
    loadSessions(pid);
  }

  // Projetos, quando a ligação ao hub fica de pé.
  useEffect(() => {
    if (!client || !link.connected || !instanceId) return;
    let stale = false;
    client
      .call<Project[]>('project.list')
      .then((ps) => {
        if (stale) return;
        const list = ps ?? [];
        const cur = projectRef.current;
        const selected = cur && list.some(p => p.id === cur) ? cur : list[0]?.id ?? null;
        setProjects(list);
        setProjectId(selected);
        let open = expandedRef.current;
        if (expandedInstance.current !== instanceId) {
          let saved = null;
          try {
            saved = localStorage.getItem('compilot.expanded.' + instanceId);
          } catch {
            /* sem armazenamento */
          }
          expandedInstance.current = instanceId;
          open = restoreExpanded(saved, list, selected);
          setExpanded(open);
          setLists(new Map());
        }
        if (cur && cur !== selected) {
          view.current++;
          setSessionId(null);
          setDraftKey(newKey());
          setForkOf(null);
          setLoadingHistory(false);
        }
        saveRemotes(Object.fromEntries(Object.entries(loadRemotes()).filter(([pid]) => list.some((p) => p.id === pid))));
        // Nos projetos recolhidos também é preciso repor o controlo remoto.
        for (const p of list) loadSessions(p.id, p.id !== selected && !open.has(p.id));
      })
      .catch(fail);
    return () => {
      stale = true;
      listRequests.current.clear();
    };
  }, [client, link.connected, instanceId, loadSessions, fail]);

  // Fora da memória, o pedido de abrir em «Por rever» caduca: entrar depois
  // pelas Definições abre em «Hoje», como sempre.
  useEffect(() => {
    if (settingsAt !== 'memoria') setMemStart(0);
  }, [settingsAt]);

  useEffect(() => {
    setNewProject(prev => prev && { ...prev, external: {} });
  }, [client, link.connected]);
  // O total também muda sem a app mexer na memória: uma conversa propõe, a
  // memória automática propõe. Conta no fim de cada pedido e de minuto a minuto.
  useEffect(() => {
    if (!memEnabled) return;
    const count = review.refresh;
    count();
    refreshPending.current = count;
    const t = setInterval(count, 60_000);
    return () => {
      clearInterval(t);
      refreshPending.current = () => {};
    };
  }, [memEnabled, review.refresh]);

  // Ao abrir (mesmo bloqueado, ou na bandeja), se ficou ligado e há para quê
  // (linksOnOpen), liga-se sozinho, para as conversas voltarem a ter as
  // ferramentas desta máquina.
  const opened = useRef(false);
  useEffect(() => {
    if (!client || !settings || opened.current) return;
    opened.current = true;
    if (!linksOnOpen(settings.openAtLogin)) return;
    setConnecting(true);
    client
      .call('link.connect', { keep: true })
      .catch(fail)
      .finally(() => setConnecting(false));
  }, [client, settings, fail]);
  useEffect(() => {
    if (connected) saveLinkWanted(true);
  }, [connected]);

  // O Codex do hub: se o tiver, as conversas novas podem ser com ele.
  const [codex, setCodex] = useState<CodexInfo | null>(null);
  useEffect(() => {
    if (!client || !link.connected) return;
    let stale = false;
    client
      .call<CodexInfo>('codex.info')
      .then((inf) => !stale && setCodex(inf && Array.isArray(inf.models) ? inf : null))
      .catch(() => !stale && setCodex(null)); // hub sem --codex, ou anterior ao Codex
    return () => {
      stale = true;
    };
  }, [client, link.connected]);

  // O prefixo dos títulos vive no agent local (vai em cada pedido ao hub).
  const sessionPrefix = settings?.sessionPrefix ?? '';
  useEffect(() => {
    if (!client) return;
    client.call('ui.prefix', { prefix: sessionPrefix }).catch(fail);
  }, [client, sessionPrefix, fail]);

  // A máquina (o nome, o que aceita de outros dispositivos) e a pasta de cada
  // projeto também vivem no agent local: é ele que se apresenta ao hub e que
  // responde quando um pedido feito noutro dispositivo quer usar esta máquina.
  const machineId = settings?.machineId ?? '';
  const machineLabel = machineDisplayName(settings?.machineName ?? '', sessionPrefix, settings?.hostName ?? '');
  const machineShare = settings?.machineShare ?? '';
  const machineVisible = settings?.machineVisible !== false;
  const machineScreen = settings?.machineScreen === true;
  const hostName = settings?.hostName ?? '';
  const firstRoot = settings?.roots[0] ?? '';
  useEffect(() => {
    if (!client || !machineId) return;
    client
      .call('ui.machine', { id: machineId, name: machineLabel, host: hostName, kind: 'desktop', share: machineShare, visible: machineVisible, screen: machineScreen, folders, root: firstRoot })
      .catch(fail);
  }, [client, machineId, machineLabel, hostName, machineShare, machineVisible, machineScreen, folders, firstRoot, fail]);

  // Modelo e esforço de cada pedido: os do compositor ou, em «omissão», os das
  // Definições; vazio deixa o Claude Code escolher.
  const model = options.model || settings?.defaultModel || '';
  const effort = options.effort || settings?.defaultEffort || '';

  // Acompanha o fim da conversa, a não ser que o utilizador tenha subido.
  useEffect(() => {
    const el = scroller.current;
    if (el && stick.current) el.scrollTop = el.scrollHeight;
  }, [messages]);

  function onScroll() {
    const el = scroller.current;
    if (el) stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  }

  async function connect() {
    if (!client) return;
    setConnecting(true);
    try {
      await client.call('link.connect');
    } catch (e) {
      fail(e);
    } finally {
      setConnecting(false);
    }
  }

  async function disconnect() {
    if (!client) return;
    saveLinkWanted(false);
    try {
      await client.call('link.disconnect');
    } catch (e) {
      fail(e);
    }
  }

  async function toggleAdmin() {
    if (!client) return;
    setAdminBusy(true);
    try {
      if (admin.active) await client.call('admin.stop');
      else await client.call('admin.start', { minutes: settings?.adminMinutes ?? 30 });
    } catch (e) {
      fail(e);
    } finally {
      setAdminBusy(false);
    }
  }

  /** Abre uma conversa: id do hub, chave provisória (ainda a correr sem id) ou null para uma nova. */
  function openChat(pid: string, key: string | null) {
    view.current++;
    stick.current = true;
    const v = view.current;
    expandProject(pid);
    setProjectId(pid);
    setSettingsAt(null);
    setForkOf(null);
    setLoadingHistory(false);
    if (!key || isTemp(key)) {
      const k = key ?? newKey();
      if (!key) setWorkflows((w) => (w[''] ? { ...w, '': false } : w));
      setSessionId(null);
      setDraftKey(k);
      viewKeyRef.current = k;
      return;
    }
    setSessionId(key);
    viewKeyRef.current = key;
    const c = chats.current.get(key);
    // Com um pedido a correr ou na fila, o que está aqui é mais recente do que o histórico do hub.
    if (c && (c.busy || c.queue.length)) return;
    chats.current.set(key, { ...(c ?? newChat(pid)), project: pid, msgs: [] });
    setChatsVer((n) => n + 1);
    if (!client) return;
    setLoadingHistory(true);
    client
      .call<HistoryMessage[]>('session.history', { session: key })
      .then((ms) => {
        if (view.current !== v) return; // ao voltar a esta conversa o histórico é pedido de novo
        const hist = (ms ?? []).filter((m) => m.text.trim() !== '' || (m.images?.length ?? 0) > 0).map(historyMsg);
        // O que foi enviado entretanto fica a seguir ao histórico.
        patchChat(key, (ch) => ({ ...ch, msgs: [...hist, ...ch.msgs] }));
      })
      .catch((e) => view.current === v && fail(e))
      .finally(() => view.current === v && setLoadingHistory(false));
  }

  async function createProject(raw: string) {
    const name = raw.trim();
    if (!name || !client || !newProject) return setNewProject(null);
    try {
      const warning = await createProjectWithMemory(client, name, newProject.links, newProject.external, p => {
        setProjects((ps) => [...ps, p]);
        setNewProject(null);
        openChat(p.id, null);
      });
      if (warning) fail(warning);
    } catch (err) {
      fail(err);
    }
  }

  async function deleteSession(s: Session) {
    if (!client) return;
    if (!window.confirm(`Remover a conversa «${s.title || 'Conversa'}»?\n\nÉ apagada do hub e não pode ser recuperada.`)) return;
    try {
      await client.call('session.delete', { session: s.id });
      setLists(prev => moveInLists(prev, s));
      chats.current.delete(s.id);
      setUnseen((u) => clearUnseen(u, s.id));
      if (s.id === viewKeyRef.current) openChat(s.project, null);
      loadSessions(s.project);
    } catch (err) {
      fail(err);
    }
  }

  async function deleteProject(p: Project) {
    if (!client) return;
    if (!window.confirm(`Remover o projeto «${p.name}» e todas as suas conversas?\n\nSão apagados do hub e não podem ser recuperados. As pastas e os ficheiros desta máquina não são tocados.`)) return;
    try {
      await client.call('project.delete', { project: p.id });
      const rest = projects.filter((x) => x.id !== p.id);
      setProjects(rest);
      listRequests.current.delete(p.id);
      setUnseen((u) => dropUnseenProject(u, p.id));
      setLists(prev => {
        const next = new Map(prev);
        next.delete(p.id);
        return next;
      });
      setExpanded(ids => withExpanded(ids, p.id, false));
      if (p.id === projectRef.current) {
        if (rest[0]) openChat(rest[0].id, null);
        else {
          view.current++;
          setProjectId(null);
          setForkOf(null);
          setLoadingHistory(false);
          setSessionId(null);
          setDraftKey(newKey());
        }
      }
    } catch (err) {
      fail(err);
    }
  }

  // Pasta principal de cada projeto nesta máquina: o ponto de partida do
  // COMPILOT. Por omissão é a primeira das definições; muda-se no cabeçalho.
  const folder = (projectId && folders[projectId]) || settings?.roots[0] || '';
  const folderChoices = [...new Set([folder, ...(settings?.roots ?? [])].filter(Boolean))];
  function setFolder(dir: string) {
    if (!projectId) return;
    setFolders((f) => {
      const next = { ...f, [projectId]: dir };
      try {
        localStorage.setItem('compilot.folders', JSON.stringify(next));
        localStorage.setItem('compilot.planRoot', dir);
      } catch {
        /* sem armazenamento: vale só nesta sessão */
      }
      return next;
    });
  }

  // O Copilot como executor é uma escolha de cada conversa; uma conversa nova
  // começa sempre sem ele.
  const workflow = !!workflows[sessionId ?? ''];
  function setWorkflow(on: boolean) {
    setWorkflows((w) => saveWorkflows({ ...w, [sessionId ?? '']: on }));
  }

  function setOptions(o: ChatOptions) {
    setOptionsState(o);
    saveOptions(o);
  }

  /** O próximo pedido continua esta conversa numa cópia nova; a original fica como está. */
  function startFork() {
    if (!sessionId || busy) return;
    view.current++;
    const k = newKey();
    setForkOf(sessionId);
    setSessionId(null);
    setDraftKey(k);
    viewKeyRef.current = k;
  }

  /** Ocupada: tem um pedido seu a correr, ou um fork dela ainda corre no hub. */
  function blocked(key: string): boolean {
    if (chats.current.get(key)?.busy) return true;
    for (const c of chats.current.values()) if (c.busy && c.hubSession === key) return true;
    return false;
  }

  /** Começa o pedido seguinte de cada conversa que tem fila e está livre. */
  function drain() {
    const c = clientRef.current;
    if (!c || !connectedRef.current) return;
    for (const [key, ch] of chats.current) {
      if (ch.queue.length === 0 || ch.injecting !== null || blocked(key)) continue;
      const [q, ...rest] = ch.queue;
      chats.current.set(key, { ...ch, queue: rest });
      void runTurn(c, key, q);
    }
    setChatsVer((n) => n + 1);
  }

  /** Enter na caixa: o pedido entra na fila desta conversa e segue logo se ela estiver livre. */
  function send(prompt: string, atts: Att[]) {
    if (!prompt || !client || !connected || !projectId) return;
    const key = viewKeyRef.current;
    if (!chats.current.has(key)) chats.current.set(key, newChat(projectId, session?.title ?? ''));
    const q: Queued = { id: ++keySeq, prompt, atts, fork: forkOf, workflow: workflow && engine !== 'codex', options, folder, engine };
    patchChat(key, (c) => (c.engine === engine ? c : { ...c, engine }));
    setForkOf(null);
    stick.current = true;
    patchChat(key, (c) => ({ ...c, title: c.title || short(prompt), queue: [...c.queue, q] }));
    drain();
    tryInject(key);
  }

  /**
   * Com a conversa a correr, entrega a primeira mensagem da fila ao pedido em
   * curso, como a CLI interativa: o Claude lê-a na pausa seguinte (entre
   * ferramentas) ou trata-a logo a seguir. Se o hub a recusar (o pedido já
   * acabou, ou o hub é antigo), volta para a fila e segue como pedido novo.
   */
  function tryInject(key: string) {
    const c = clientRef.current;
    const ch = chats.current.get(key);
    if (!c || !ch || !ch.busy || !ch.canInject || !ch.hubSession || ch.injecting !== null) return;
    const q = ch.queue[0];
    if (!q || q.workflow || q.fork) return;
    const shown: Msg = { ...textMsg('user', q.prompt), attachments: q.atts.map((a) => ({ name: a.name, url: a.url })) };
    patchChat(key, (x) => ({ ...x, injecting: q.id, queue: x.queue.slice(1), msgs: splitForInject(x.msgs, shown) }));
    // A conversa pode mudar de chave entretanto (um fork ganha o id no fim): procura-a pela mensagem.
    const where = () => [...chats.current.entries()].find(([, x]) => x.injecting === q.id)?.[0];
    const req = { session: ch.hubSession, prompt: q.prompt, attachments: q.atts.length ? q.atts.map((a) => ({ name: a.name, media_type: a.mediaType, data: a.data })) : undefined };
    c.call<{ accepted?: boolean }>('chat.inject', req)
      .then((r) => !!r?.accepted)
      .catch(() => false)
      .then((ok) => {
        const k = where();
        if (!k) return;
        patchChat(k, (x) => (ok ? { ...x, injecting: null } : { ...x, injecting: null, queue: [q, ...x.queue], msgs: unsplitInject(x.msgs, shown) }));
        if (ok) tryInject(k);
        drain();
      });
  }

  function unqueue(id: number) {
    patchChat(viewKeyRef.current, (c) => ({ ...c, queue: c.queue.filter((q) => q.id !== id) }));
  }

  async function runTurn(client: AgentClient, key0: string, q: Queued) {
    const run = { key: key0 }; // muda quando a conversa ganha id no hub
    const pid = chats.current.get(key0)?.project ?? '';
    const { prompt, atts, fork, options } = q;
    const from = fork ?? (isTemp(key0) ? null : key0);
    const inView = () => viewKeyRef.current === run.key;
    const patch = (fn: (c: Chat) => Chat) => patchChat(run.key, fn);
    const update = (fn: (m: Msg) => Msg) =>
      patch((c) => {
        const i = c.msgs.length - 1;
        if (i < 0 || c.msgs[i].role !== 'assistant') return c;
        const msgs = c.msgs.slice();
        msgs[i] = fn(c.msgs[i]);
        return { ...c, msgs };
      });
    const agents = (fn: (list: AgentRun[]) => AgentRun[]) =>
      patch((c) => {
        const list = fn(c.agents);
        return list === c.agents ? c : { ...c, agents: list };
      });
    /** A conversa ganhou id no hub: passa a ser conhecida por ele (e a fila vai com ela). */
    const rekey = (id: string) => {
      const old = run.key;
      const c = chats.current.get(old);
      if (!id || id === old || !c) return;
      chats.current.delete(old);
      chats.current.set(id, c);
      run.key = id;
      setUnseen((u) => moveUnseen(u, old, id));
      if (viewKeyRef.current === old) {
        viewKeyRef.current = id;
        setSessionId(id);
        setForkOf(null);
        if (isTemp(old)) setWorkflows((w) => (w[''] ? saveWorkflows({ ...w, [id]: true, '': false }) : w));
      }
      setChatsVer((n) => n + 1);
    };

    const shown: Msg = { ...textMsg('user', prompt), attachments: atts.map((a) => ({ name: a.name, url: a.url })) };
    // O Codex não recebe mensagens a meio do pedido: o que se escrever fica na fila.
    patch((c) => ({ ...c, busy: true, hubSession: from, canInject: !q.workflow && q.engine !== 'codex', msgs:[...c.msgs, shown, { role: 'assistant', parts: [], streaming: true }] }));

    const usageTurn = trackUsage(usage.refresh);
    const finish = () => {
      usageTurn.finish();
      // Um agente que ainda apareça a correr foi interrompido com o pedido (só os de
      // segundo plano continuam, e só com o processo vivo do controlo remoto).
      patch((c) => ({ ...c, busy: false, hubSession: null, canInject: false, agents: settleAgents(c.agents, !!c.remoteUrl) }));
      loadSessions(pid);
      drain();
    };

    // Conversa com o Copilot como executor: o pedido vira um plano (o COMPILOT
    // planeia nesta mesma conversa) e segue para o ecrã de planos, para aprovar.
    if (q.workflow) {
      const root = q.folder;
      try {
        if (!root) throw new Error('Para o Copilot executar, adiciona nas Definições a pasta do projeto.');
        if (fork) throw new Error('Envia primeiro um pedido normal para criar a cópia; depois liga o Copilot.');
        const plan = await client.call<Plan>(
          'orch.plan.create',
          { root, project: pid, session: from ?? undefined, request: prompt, model: model || undefined, effort: effort || undefined, executor: 'copilot' },
          (ev) => {
            usageTurn.event(ev);
            if (ev?.type === 'compilot_session') patch((c) => ({ ...c, hubSession: ev.session_id }));
            else if (ev?.type === 'assistant') {
              for (const b of ev.message?.content ?? []) {
                if (b?.type === 'tool_use') update((m) => upsertTool(m, b.id, toolName(b.name), toolDetail(b.input)));
              }
            }
          },
        );
        const tasks = plan.tarefas.map((t, i) => `${i + 1}. **${t.id}** — ${t.descricao}`).join('\n');
        update((m) => ({
          ...appendText(m, `Plano **${plan.titulo}** (${plan.tarefas.length} tarefa${plan.tarefas.length === 1 ? '' : 's'}), para o Copilot executar e eu auditar:\n\n${tasks}\n\nEstá em **Planos**, à espera de aprovação. Nada foi alterado.`),
          streaming: false,
        }));
        if (plan.sessao) {
          setWorkflows((w) => saveWorkflows({ ...w, [plan.sessao!]: true }));
          rekey(plan.sessao);
        }
        setFocusPlan({ root, id: plan.id });
        answered(run.key, pid);
        if (inView()) setSettingsAt('planos');
        else note(`Plano «${plan.titulo}» pronto em Planos, à espera de aprovação.`);
      } catch (e) {
        update((m) => ({ ...m, streaming: false, error: errText(e) }));
        if (!inView()) fail(e);
      } finally {
        finish();
      }
      return;
    }

    const viaCodex = q.engine === 'codex';
    const req = {
      project: pid,
      session: from ?? undefined,
      fork: fork ? true : undefined,
      prompt,
      engine: viaCodex ? 'codex' : undefined,
      model: (viaCodex ? options.codexModel : model) || undefined,
      effort: (viaCodex ? options.codexEffort : effort) || undefined,
      mode: options.mode === 'plan' ? 'plan' : 'bypassPermissions',
      write: options.mode === 'bypassPermissions' ? true : undefined,
      // Só leitura também não escreve na memória (o Plan já não escreve).
      memory: options.mode === 'readonly' ? 'read' : undefined,
      memory_from: !from && !fork ? chats.current.get(run.key)?.memoryFrom : undefined,
      root: q.folder || undefined,
      attachments: atts.length ? atts.map((a) => ({ name: a.name, media_type: a.mediaType, data: a.data })) : undefined,
      // O pedido não morre com a ligação: continua no hub e retoma-se de onde ficou.
      detach: true,
    };
    // O que é preciso para o retomar: o id que o hub lhe deu e quantos eventos já chegaram.
    const track: Track = { sid: '', turn: '', seen: 0 };
    const live = !!chats.current.get(run.key)?.remoteUrl; // em controlo remoto o processo já sobrevive
    const waiting = waitNote(update);
    const onEvent = (ev: any) => {
      usageTurn.event(ev);
      track.seen = ev?.type === 'compilot_gap' && typeof ev.next === 'number' ? ev.next : track.seen + 1;
      if (ev?.type === 'compilot_session') {
        track.sid = ev.session_id;
        track.turn = typeof ev.turn === 'string' ? ev.turn : '';
        if (track.turn) following.current.add(track.sid);
        patch((c) => ({ ...c, hubSession: ev.session_id })); // num fork é o id de origem; o novo vem no resultado
        if (!fork) rekey(ev.session_id);
        tryInject(run.key); // o que foi escrito antes de o hub dar o id
      } else if (ev?.type === 'compilot_gap') {
        update((m) => appendText(m, '\n\n_(parte desta resposta perdeu-se com a queda da ligação; reabre a conversa no fim para a ver inteira)_\n\n'));
      } else if (ev?.type === 'compilot_inject') {
        // Escrito por um link de coworking a meio deste pedido (sem «by» é o que se escreveu aqui).
        if (ev.by) patch((c) => ({ ...c, msgs: splitForInject(c.msgs, textMsg('user', ev.prompt, ev.by)) }));
      } else if (fromPhone(ev)) {
        // Em controlo remoto: escrito no telemóvel a meio deste pedido.
        const text = replayText(ev.message?.content);
        if (text) patch((c) => ({ ...c, msgs: splitForInject(c.msgs, textMsg('user', text)) }));
      } else {
        applyClaudeEvent(ev, update, agents);
      }
    };
    try {
      const epoch = linkEpoch.current;
      let res: TurnResult;
      try {
        res = await client.call<TurnResult>('chat.send', req, onEvent);
      } catch (e) {
        if (!(track.turn || live) || !(await linkDropped(epoch, e))) throw e;
        if (!track.turn) {
          // Controlo remoto: o processo vivo continua; quem o vigia mostra o resto.
          update((m) => ({ ...m, streaming: false, note: NOTE_LIVE }));
          return;
        }
        res = await followTurn(track, { write: req.write, root: req.root }, onEvent, waiting, true);
      }
      update((m) => closeReply(m, res.text, res.is_error));
      if (res.session_id) rekey(res.session_id);
      answered(run.key, pid);
    } catch (e) {
      update((m) => ({ ...m, streaming: false, note: undefined, error: errText(e) }));
      if (!inView()) fail(e);
    } finally {
      if (track.sid) following.current.delete(track.sid);
      finish();
    }
  }

  // Pedidos que continuam no hub sem a ligação. Um pedido feito aqui é retomado
  // por quem o fez (runTurn); um que ficou a correr sem esta janela (a app
  // fechou, o Windows reiniciou) é apanhado na lista de conversas (syncRunning).
  const following = useRef(new Set<string>()); // conversas com um pedido acompanhado aqui
  const skipTurns = useRef(new Set<string>()); // pedidos que não se voltam a tentar retomar

  /** Mostra (e tira) na resposta em curso o aviso de que se está à espera da ligação. */
  function waitNote(update: (fn: (m: Msg) => Msg) => void) {
    let on = false;
    return (w: boolean) => {
      if (w === on) return;
      on = w;
      update((m) => ({ ...m, note: w ? NOTE_OFFLINE : undefined }));
    };
  }

  /**
   * Acompanha até ao resultado um pedido que está a correr no hub: espera pela
   * ligação, retoma-o com chat.attach a partir do último evento recebido, e
   * repete se a ligação voltar a cair. dropped: chega-se aqui por a ligação ter
   * caído (mostra logo o aviso).
   */
  async function followTurn(track: Track, params: { write?: boolean; root?: string }, onEvent: (ev: any) => void, waiting: (w: boolean) => void, dropped: boolean): Promise<TurnResult> {
    for (let first = true; ; first = false) {
      if (dropped || !first || !connectedRef.current) waiting(true);
      await untilConnected();
      const c = clientRef.current;
      if (!c) {
        await sleep(500);
        continue;
      }
      const epoch = linkEpoch.current;
      try {
        const r = await c.call<AttachResult>('chat.attach', { session: track.sid, turn: track.turn, from: track.seen, ...params }, (ev) => {
          waiting(false);
          onEvent(ev);
        });
        waiting(false);
        if (r?.state === 'done' && r.result) return r.result;
        skipTurns.current.add(track.turn);
        if (r?.state === 'failed') throw new TurnError(r.error || 'O pedido falhou.');
        if (r?.state === 'replaced') throw new TurnError('Este pedido passou a ser acompanhado noutra janela do COMPILOT.');
        throw new TurnError('A ligação caiu e o hub já não tem este pedido (pode ter sido reiniciado). Vê o que ficou feito e pede para continuar.');
      } catch (e) {
        if (e instanceof TurnError || !(await linkDropped(epoch, e))) throw e;
      }
    }
  }

  /** Depois de session.list: retoma os pedidos que ficaram a correr no hub sem esta janela. */
  function syncRunning(pid: string, ss: Session[]) {
    const c = clientRef.current;
    if (!c) return;
    let pending = false;
    for (const s of ss) {
      const info = s.running;
      if (!info || s.remote || following.current.has(s.id) || skipTurns.current.has(info.turn)) continue;
      const all = [...chats.current.values()];
      if (chats.current.get(s.id)?.busy || all.some((x) => x.busy && x.hubSession === s.id)) continue; // é um pedido desta janela
      // Um pedido daqui que ainda não recebeu o id do hub pode ser este: vê-se daqui a pouco.
      if (all.some((x) => x.busy && !x.hubSession)) {
        pending = true;
        continue;
      }
      void followRunning(c, s, pid);
    }
    if (pending) setTimeout(() => loadSessions(pid), 2000);
  }
  syncRunningRef.current = syncRunning;

  /** Mostra e acompanha um pedido que já estava a correr no hub quando esta janela o encontrou. */
  async function followRunning(c: AgentClient, s: Session, pid: string) {
    const sid = s.id;
    const info = s.running!;
    following.current.add(sid);
    const eng: Engine = s.engine === 'codex' ? 'codex' : 'claude';
    // O que já estava à vista fica até o histórico chegar (um pedido de um link de
    // coworking numa conversa aberta não a pode apagar por instantes).
    const before = [...(chats.current.get(sid)?.msgs ?? [])];
    const asked = textMsg('user', info.prompt, info.by);
    chats.current.set(sid, { ...(chats.current.get(sid) ?? newChat(pid, s.title)), project: pid, engine: eng, busy: true, hubSession: sid, canInject: eng !== 'codex', msgs: [...before, asked, { role: 'assistant', parts: [], streaming: true }] });
    setChatsVer((n) => n + 1);
    const patch = (fn: (ch: Chat) => Chat) => patchChat(sid, fn);
    const update = (fn: (m: Msg) => Msg) =>
      patch((ch) => {
        const i = ch.msgs.length - 1;
        if (i < 0 || ch.msgs[i].role !== 'assistant') return ch;
        const msgs = ch.msgs.slice();
        msgs[i] = fn(ch.msgs[i]);
        return { ...ch, msgs };
      });
    const agents = (fn: (list: AgentRun[]) => AgentRun[]) =>
      patch((ch) => {
        const list = fn(ch.agents);
        return list === ch.agents ? ch : { ...ch, agents: list };
      });
    const track: Track = { sid, turn: info.turn, seen: 0 };
    const usageTurn = trackUsage(usage.refresh);
    const onEvent = (ev: any) => {
      usageTurn.event(ev);
      track.seen = ev?.type === 'compilot_gap' && typeof ev.next === 'number' ? ev.next : track.seen + 1;
      if (ev?.type === 'compilot_session') return;
      if (ev?.type === 'compilot_gap') update((m) => appendText(m, '_(o início desta resposta já não está no hub; reabre a conversa no fim para a ver inteira)_\n\n'));
      else if (ev?.type === 'compilot_inject') {
        if (ev.by) patch((ch) => ({ ...ch, msgs: splitForInject(ch.msgs, textMsg('user', ev.prompt, ev.by)) }));
      } else applyClaudeEvent(ev, update, agents);
    };
    try {
      // O hub corta o histórico antes deste pedido: o que ele já fez vem pelos eventos.
      const ms = await c.call<HistoryMessage[]>('session.history', { session: sid }).catch(() => null);
      const hist = (ms ?? []).filter((m) => m.text.trim() !== '' || (m.images?.length ?? 0) > 0).map(historyMsg);
      // Se a última pergunta é a mesma, o que está à vista está em dia, e tem as
      // ferramentas e os agentes que o histórico não traz.
      const lastAsked = (list: Msg[]) => replyText(list.filter((m) => m.role === 'user').pop());
      if (ms && lastAsked(hist) !== lastAsked(before)) patch((ch) => ({ ...ch, msgs: [...hist, ...ch.msgs.slice(before.length)] }));
      const root = folders[pid] || settings?.roots[0] || '';
      const res = await followTurn(track, { write: info.write || undefined, root: root || undefined }, onEvent, waitNote(update), false);
      update((m) => closeReply(m, res.text, res.is_error));
      answered(sid, pid);
    } catch (e) {
      skipTurns.current.add(info.turn);
      update((m) => ({ ...m, streaming: false, note: undefined, error: errText(e) }));
    } finally {
      usageTurn.finish();
      following.current.delete(sid);
      patch((ch) => ({ ...ch, busy: false, hubSession: null, canInject: false, agents: settleAgents(ch.agents, !!ch.remoteUrl) }));
      loadSessions(pid);
      drain();
    }
  }

  /** Para o pedido a correr na conversa aberta; a fila dela continua. */
  function cancel() {
    const sid = chats.current.get(viewKeyRef.current)?.hubSession;
    if (client && sid) client.call('chat.cancel', { session: sid }).catch(fail);
  }

  // Controlo remoto. As conversas com ele ligado ficam vigiadas (os pedidos
  // feitos no telemóvel aparecem aqui) e, em cada ligação ao hub, voltam a
  // receber as ferramentas desta máquina (o hub pode ter reiniciado sem elas).
  const watching = useRef(new Set<string>());
  const reattached = useRef(new Set<string>());
  /** Conversas cujo remote.set ainda não respondeu: o hub pode estar a relançar o processo. */
  const reattaching = useRef(new Set<string>());
  const [remotePending, setRemotePending] = useState<string | null>(null);
  const remoteBusy = remotePending !== null && remotePending === sessionId;
  /** Por projeto: quantas vezes já se esperou pelas que o hub ainda não reabriu, e a espera em curso. */
  const lateTries = useRef(new Map<string, number>());
  const lateTimers = useRef(new Map<string, number>());
  useEffect(() => {
    if (connected) return;
    reattached.current.clear();
    lateTries.current.clear();
    for (const t of lateTimers.current.values()) window.clearTimeout(t);
    lateTimers.current.clear();
  }, [connected]);

  /** Opções do processo vivo: as do próximo pedido nesta conversa. */
  function remoteParams(pid: string) {
    const dir = folders[pid] || settings?.roots[0] || '';
    return {
      model: model || undefined,
      effort: effort || undefined,
      mode: options.mode === 'plan' ? 'plan' : 'bypassPermissions',
      write: options.mode === 'bypassPermissions' ? true : undefined,
      memory: options.mode === 'readonly' ? 'read' : undefined,
      root: dir || undefined,
    };
  }

  /** Recebe os pedidos feitos noutro lado (telemóvel, claude.ai) numa conversa em controlo remoto. */
  function watchRemote(c: AgentClient, sid: string, pid: string) {
    if (watching.current.has(sid)) return;
    watching.current.add(sid);
    if (!chats.current.has(sid)) chats.current.set(sid, newChat(pid));
    const patch = (fn: (ch: Chat) => Chat) => patchChat(sid, fn);
    const remoteBusyState = { busy: true, remoteTurn: true, hubSession: sid, canInject: true };
    /** A resposta em curso do pedido remoto (criada se ainda não houver). */
    const update = (fn: (m: Msg) => Msg) =>
      patch((ch) => {
        const last = ch.msgs[ch.msgs.length - 1];
        const msgs = last?.role === 'assistant' && last.streaming ? ch.msgs.slice() : [...ch.msgs, { role: 'assistant' as const, parts: [], streaming: true }];
        msgs[msgs.length - 1] = fn(msgs[msgs.length - 1]);
        return { ...ch, msgs, ...remoteBusyState };
      });
    // Os agentes mudam sem mexer na resposta: um de segundo plano pode acabar
    // depois do pedido, e isso não é um pedido novo.
    const agents = (fn: (list: AgentRun[]) => AgentRun[]) =>
      patch((ch) => {
        const list = fn(ch.agents);
        return list === ch.agents ? ch : { ...ch, agents: list };
      });
    // Um pedido desta janela recebe os seus eventos pelo chat.send.
    const ownTurn = () => {
      const ch = chats.current.get(sid);
      return !!ch && ch.busy && !ch.remoteTurn;
    };
    const usageWatch = trackUsage(usage.refresh);
    c.call('remote.watch', { session: sid }, (ev) => {
      usageWatch.event(ev);
      if (ev?.type === 'compilot_remote') {
        patch((ch) => ({ ...ch, remoteUrl: ev.state === 'on' ? ev.url : undefined }));
        // Já vai um pedido a meio (do telemóvel, ou daqui antes de a ligação cair): o resto aparece aqui.
        if (ev.state === 'on' && ev.busy && !chats.current.get(sid)?.busy) update((m) => m);
        return;
      }
      // Mudaram-lhe o nome no telemóvel ou no claude.ai (o hub já o gravou).
      if (ev?.type === 'system' && ev.subtype === 'session_title_changed') {
        if (typeof ev.title === 'string') sessionChanged(pid, sid, { title: ev.title });
        return;
      }
      if (ownTurn()) return;
      const typed = ev?.type === 'compilot_inject' ? (ev.by ? String(ev.prompt ?? '') : '') : fromPhone(ev) ? replayText(ev.message?.content) : null;
      if (typed !== null) {
        if (!typed) return;
        patch((ch) => {
          const msgs = ch.msgs.map((m) => (m.streaming ? { ...m, streaming: false } : m));
          return { ...ch, msgs: [...msgs, textMsg('user', typed, ev.by), { role: 'assistant', parts: [], streaming: true }], ...remoteBusyState };
        });
      } else if (ev?.type === 'result') {
        if (!chats.current.get(sid)?.remoteTurn) return;
        patch((ch) => {
          const msgs = ch.msgs.slice();
          const i = msgs.length - 1;
          if (i >= 0 && msgs[i].role === 'assistant') msgs[i] = closeReply(msgs[i], ev.result ?? '', !!ev.is_error);
          return { ...ch, msgs, busy: false, remoteTurn: false, hubSession: null, canInject: false, agents: settleAgents(ch.agents, true) };
        });
        answered(sid, pid);
        loadSessions(pid);
        drain();
      } else {
        applyClaudeEvent(ev, update, agents);
      }
    })
      .catch(() => {})
      .finally(() => {
        watching.current.delete(sid);
        patch((ch) => ({
          ...ch,
          remoteUrl: undefined,
          agents: ch.busy && !ch.remoteTurn ? ch.agents : settleAgents(ch.agents, false), // o processo vivo acabou
          ...(ch.remoteTurn ? { busy: false, remoteTurn: false, hubSession: null, canInject: false, msgs: ch.msgs.map((m) => (m.streaming ? { ...m, streaming: false } : m)) } : {}),
        }));
      });
  }

  /** Depois de session.list: vigia as conversas em controlo remoto e dá-lhes as ferramentas desta ligação. */
  function syncRemote(pid: string, ss: Session[]) {
    const c = clientRef.current;
    if (!c) return;
    const { [pid]: known = [], ...others } = loadRemotes();
    const ids = ss.filter((s) => s.remote).map((s) => s.id);
    // Um hub acabado de arrancar ainda está a reabrir estas no claude.ai: volta a
    // ver daqui a pouco, antes de as dar por desligadas.
    const late = known.filter((id) => !reattached.current.has(id) && ss.some((s) => s.id === id && !s.remote));
    const tries = lateTries.current.get(pid) ?? 0;
    if (late.length && tries < 12) {
      ids.push(...late);
      if (!lateTimers.current.has(pid)) {
        lateTries.current.set(pid, tries + 1);
        const look = () => {
          lateTimers.current.delete(pid);
          if (clientRef.current !== c || !connectedRef.current) return;
          loadSessions(pid);
        };
        lateTimers.current.set(pid, window.setTimeout(look, 5000));
      }
    }
    saveRemotes(ids.length ? { ...others, [pid]: ids } : others);
    for (const s of ss) {
      if (!s.remote) continue;
      if (!reattached.current.has(s.id)) {
        reattached.current.add(s.id);
        // Com as opções com que foi ligado: assim o hub não relança o processo.
        const p = { ...remoteParams(pid), model: s.remote.model || undefined, effort: s.remote.effort || undefined, mode: s.remote.mode || undefined };
        // Se as ferramentas mudaram, o hub relança o processo na mesma. Só se vigia
        // depois: a vigia do antigo acabava com ele e o botão ficava em «desligado».
        const { url } = s.remote;
        if (!chats.current.has(s.id)) chats.current.set(s.id, newChat(pid));
        patchChat(s.id, (ch) => ({ ...ch, remoteUrl: url }));
        reattaching.current.add(s.id);
        c.call('remote.set', { session: s.id, enabled: true, ...p })
          .catch(fail)
          .finally(() => {
            reattaching.current.delete(s.id);
            watchRemote(c, s.id, pid);
          });
      } else if (!reattaching.current.has(s.id)) watchRemote(c, s.id, pid);
    }
  }
  syncRemoteRef.current = syncRemote;

  async function toggleRemote() {
    const c = clientRef.current;
    if (!c || !sessionId || !projectId) return;
    const sid = sessionId;
    const pid = projectId;
    const on = !!chats.current.get(sid)?.remoteUrl;
    if (on && !window.confirm('Desligar o controlo remoto desta conversa?\n\nO processo no hub termina e a conversa deixa de responder no telemóvel e no claude.ai.')) return;
    setRemotePending(sid);
    try {
      const r = await c.call<{ enabled: boolean; url?: string }>('remote.set', { session: sid, enabled: !on, ...remoteParams(pid) });
      if (!chats.current.has(sid)) chats.current.set(sid, newChat(pid));
      if (r.enabled) {
        reattached.current.add(sid);
        patchChat(sid, (ch) => ({ ...ch, remoteUrl: r.url }));
        watchRemote(c, sid, pid);
        note('Controlo remoto ligado: a conversa está aberta na app do Claude (separador Code) e no claude.ai.');
      } else {
        patchChat(sid, (ch) => ({ ...ch, remoteUrl: undefined }));
      }
      loadSessions(pid);
    } catch (e) {
      fail(e);
    } finally {
      setRemotePending(null);
    }
  }

  // Links de coworking. O hub manda a lista sempre que muda; em cada ligação, os
  // links voltam a receber as ferramentas desta máquina. null: o hub não os tem.
  const [showCowork, setShowCowork] = useState(false);
  /** O que cada link leva desta máquina: a pasta principal do projeto e os modelos por omissão. */
  const shareOwner = useCallback((s: { project: string; engine?: string }) => ({
    root: folders[s.project] || settings?.roots[0] || undefined,
    model: (s.engine === 'codex' ? options.codexModel : model) || undefined,
    effort: (s.engine === 'codex' ? options.codexEffort : effort) || undefined,
  }), [folders, settings, options, model, effort]);
  const cowork = useCoworkLinks(connected ? client : null, settings ? shareOwner : null, saveHasShares, fail);
  useEffect(() => {
    if (!client || !connected || !cowork || !settings) return;
    for (const s of cowork.shares) {
      if (s.pending) continue;
      // Um pedido feito pelo link aparece aqui como se tivesse sido feito nesta janela.
      if (s.turn && !following.current.has(s.session) && !skipTurns.current.has(s.turn) && !chats.current.get(s.session)?.busy) {
        loadSessions(s.project);
      }
    }
  }, [client, connected, cowork, settings, folders, options, model, effort, loadSessions]);
  const sharesOf = (sid: string | null): Share[] => (sid && cowork ? cowork.shares.filter((s) => s.session === sid) : []);

  function startRename(s: Session, side = false) {
    setRenaming({ id: s.id, title: s.title, side });
  }
  // O menu de mover fecha com um clique fora dele ou com Esc.
  useEffect(() => {
    if (!showMove) return;
    const down = (e: MouseEvent) => {
      if (!(e.target instanceof Element && e.target.closest('.move-wrap'))) setShowMove(false);
    };
    const key = (e: globalThis.KeyboardEvent) => e.key === 'Escape' && setShowMove(false);
    window.addEventListener('mousedown', down);
    window.addEventListener('keydown', key);
    return () => {
      window.removeEventListener('mousedown', down);
      window.removeEventListener('keydown', key);
    };
  }, [showMove]);

  // Ao trocar de conversa, a edição do nome e o menu de mover são abandonados.
  useEffect(() => {
    setShowMove(false);
    setRenaming(null);
    setShowCowork(false);
  }, [sessionId]);

  /** Muda o nome de um projeto (a pasta e as conversas ficam). */
  async function renameProject(pid: string, raw: string) {
    setRenamingProject(null);
    const c = clientRef.current;
    const name = raw.replace(/\s+/g, ' ').trim();
    const old = projects.find((p) => p.id === pid)?.name ?? '';
    if (!c || !name || name === old) return;
    try {
      const r = await c.call<{ name: string }>('project.rename', { project: pid, name });
      setProjects((ps) => ps.map((p) => (p.id === pid ? { ...p, name: r.name } : p)).sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase())));
    } catch (e) {
      fail(e);
    }
  }

  /** Passa uma conversa para outro projeto; se for a aberta, a vista vai com ela. */
  async function moveSession(s: Session, to: string) {
    setShowMove(false);
    const c = clientRef.current;
    const { id: sid, project: from } = s;
    if (!c || !from || to === from) return;
    const ch = chats.current.get(sid);
    if (active(ch)) return fail(new Error('Esta conversa tem um pedido a correr: espera que acabe.'));
    try {
      await c.call('session.move', { session: sid, project: to });
      patchChat(sid, chat => ({ ...chat, project: to }));
      setUnseen((u) => moveUnseen(u, sid, sid, to));
      setLists(prev => moveInLists(prev, s, to));
      note(`Conversa movida para «${projects.find((p) => p.id === to)?.name ?? 'outro projeto'}».`);
      if (sid === viewKeyRef.current) {
        // A conversa aberta fica como está (sem recarregar o histórico); só muda o projeto à volta.
        setExpanded(ids => withExpanded(ids, to, true));
        setProjectId(to);
      }
      loadSessions(from);
      loadSessions(to);
    } catch (e) {
      fail(e);
    }
  }

  /** Muda o nome da conversa no hub (e no claude.ai, se estiver em controlo remoto). */
  async function renameSession(s: Session, title: string) {
    setRenaming(null);
    const c = clientRef.current;
    const t = title.replace(/\s+/g, ' ').trim();
    const { id: sid, project: pid, title: old } = s;
    if (!c || !t || t === old) return;
    setLists(prev => patchSession(prev, pid, sid, { title: t }));
    try {
      const r = await c.call<{ title: string }>('session.rename', { session: sid, title: t });
      sessionChanged(pid, sid, { title: r.title });
    } catch (e) {
      setLists(prev => patchSession(prev, pid, sid, { title: old }));
      fail(e);
    }
  }

  async function saveSettings(patch: SettingsPatch) {
    setSettings(await api.setSettings(patch));
    setAgent(await api.getAgent());
  }

  const project = projects.find((p) => p.id === projectId) ?? null;

  async function pickFolder() {
    const dir = await api.pickFolder();
    if (!dir) return;
    setFolder(dir);
    const roots = settings?.roots ?? [];
    if (!roots.includes(dir)) {
      // Só a lista de pastas muda: o agent não reinicia nem se desliga do hub.
      api
        .setSettings({ roots: [...roots, dir] })
        .then(setSettings)
        .catch(fail);
    }
  }
  const session = sessions.find((s) => s.id === sessionId) ?? null;
  const chatTitle = forkOf ? `Fork de «${sessions.find((s) => s.id === forkOf)?.title ?? 'conversa'}» — o próximo pedido cria a cópia` : session ? session.title : current?.title || 'Nova conversa';
  // Memórias que esta conversa lê além da da empresa e da do projeto: as dela, se as mudou, senão as do projeto.
  const memOwn = session && !forkOf ? session.memory_from !== undefined : current?.memoryFrom !== undefined;
  const memLinks = (session && !forkOf ? session.memory_from : current?.memoryFrom) ?? project?.memory_from ?? [];

  /** Muda as memórias ligadas da conversa à vista; null volta às do projeto. */
  async function setChatMemory(links: string[] | null) {
    if (session && !forkOf) {
      if (!client) return;
      try {
        const r = await client.call<{ memory_from: string[] | null }>('session.setMemory', { session: session.id, memory_from: links });
        sessionChanged(session.project, session.id, { memory_from: r.memory_from ?? undefined });
      } catch (err) {
        fail(err);
      }
      return;
    }
    if (!projectId) return;
    if (!chats.current.has(viewKey)) chats.current.set(viewKey, newChat(projectId));
    patchChat(viewKey, (c) => ({ ...c, memoryFrom: links ?? undefined }));
  }
  // O motor: o da conversa, se ela já começou; senão o escolhido para as novas (se o hub tiver o Codex).
  const startedEngine: Engine | null = session ? (session.engine === 'codex' ? 'codex' : 'claude') : (current?.engine ?? (forkOf ? 'claude' : null));
  const engine: Engine = startedEngine ?? (codex && options.engine === 'codex' ? 'codex' : 'claude');
  const adminLeft = admin.active && admin.until ? Math.max(0, Math.ceil((new Date(admin.until).getTime() - now) / 60000)) : 0;
  const direct = settings?.hubMode === 'direct';
  const connectLabel = direct ? 'Ligar ao hub' : 'Ligar ao relay';
  const unconfigured = !!settings && (!settings.hasPassword || (direct ? !!hubAddressError(settings.hubAddr) : !settings.relayUrl || !settings.hasToken));

  // Conversas com pedidos a correr ou na fila, para a lista à esquerda.
  const active = (c?: Chat) => !!c && (c.busy || c.queue.length > 0);
  const projectActive = (pid: string) => [...chats.current.values()].some((c) => c.project === pid && active(c));
  // As conversas novas só aparecem na lista do hub quando o primeiro pedido acaba.
  const unlisted = unlistedChats(chats.current, lists);

  let statusClass = 'off';
  let statusText = 'Desligado';
  if (!agent.running) {
    statusClass = 'bad';
    statusText = unconfigured ? 'Por configurar' : 'Agent parado';
  } else if (connecting) {
    statusClass = 'wait';
    statusText = 'A ligar…';
  } else if (connected) {
    statusClass = 'on';
    statusText = 'Ligado';
  } else if (client && link.reconnecting) {
    statusClass = 'wait';
    statusText = link.attempts ? `A religar… (${link.attempts})` : 'A religar…';
  }
  const reconnecting = !!client && !connected && !!link.reconnecting;
  const statusTitle = reconnecting ? `A ligação caiu e o COMPILOT está a tentar de novo sozinho.${link.last_error ? `\nÚltimo erro: ${link.last_error}` : ''}` : link.target || agent.error || '';

  const activityView = (
    <div className="settings-module">
      <h2>Atividade</h2>
      <p className="hint">Cada ferramenta que o COMPILOT usa nesta máquina e o estado da ligação.</p>
      <div className="log activity-log">
        {log.length === 0 && <div className="muted pad">Sem registos.</div>}
        {log.map((l, i) => (
          <div key={i}>{l}</div>
        ))}
      </div>
    </div>
  );
  const adminControl = admin.available ? (
    <button
      type="button"
      className={admin.active ? 'danger' : 'secondary'}
      onClick={toggleAdmin}
      disabled={adminBusy}
      title={admin.active ? 'Carrega para desligar já' : `Deixa o controller desta máquina (${admin.target}) alcançável pelo relay durante ${settings?.adminMinutes ?? 30} min`}
    >
      {admin.active ? `Desligar o modo administração · ${adminLeft} min` : 'Ligar o modo administração agora'}
    </button>
  ) : null;

  return (
    <div className="app">
      <header className="top">
        <div className={'status ' + statusClass} title={statusTitle}>
          <span className="dot" />
          {!connected && statusText}
        </div>
        {agent.running &&
          (connected || reconnecting ? (
            <button className="secondary" onClick={disconnect} title={reconnecting ? 'Deixa de tentar ligar' : undefined}>
              Desligar
            </button>
          ) : (
            <button onClick={connect} disabled={!client || connecting}>
              {connectLabel}
            </button>
          ))}
        <div className="spacer" />
        {admin.available && admin.active && (
          <button
            className={admin.active ? 'danger' : 'secondary'}
            onClick={toggleAdmin}
            disabled={adminBusy}
            title={admin.active ? 'Carrega para desligar já' : `Deixa o controller desta máquina (${admin.target}) alcançável pelo relay durante ${settings?.adminMinutes ?? 30} min`}
          >
            {admin.active ? `Administração ligada · ${adminLeft} min` : 'Modo administração'}
          </button>
        )}
        {agent.running && (
          <button className="secondary" onClick={() => void api.openBrowser()} title="Navegar pelo canal cifrado até ao hub">
            Browser
          </button>
        )}
        {memEnabled && memPending > 0 && (
          <button
            className="secondary review-btn"
            onClick={() => (setMemStart((n) => n + 1), setSettingsAt('memoria'))}
            disabled={!settings}
            title={`Memória: ${memPending} proposta${memPending === 1 ? '' : 's'} à espera da tua aprovação. Abre «Por rever».`}
          >
            Por rever <span className="state pausado">{memPending}</span>
          </button>
        )}
        <button className={'secondary' + (settingsAt ? ' active' : '')} onClick={() => setSettingsAt(settingsAt ? null : 'ligacao')} disabled={!settings}>
          Definições
        </button>
        <button className="secondary lock-btn" onClick={lockNow} disabled={!settings} title="Bloquear o COMPILOT (Ctrl+L): tapa a janela até escreveres a password. O trabalho em curso continua." aria-label="Bloquear">
          <IconLock />
        </button>
      </header>

      <div className="body">
        {!sideOpen && (
          <aside className="side rail">
            <button className="icon-btn" onClick={() => setSide(true)} title="Mostrar projetos e conversas (Ctrl+B)" aria-label="Mostrar projetos e conversas">
              <IconSidebar />
            </button>
            <button className="icon-btn" disabled={!project} onClick={() => project && openChat(project.id, null)} title="Nova conversa" aria-label="Nova conversa">
              <IconPlus />
            </button>
            {[...chats.current.values()].some((c) => active(c)) && <span className="running" title="Há conversas a correr" />}
            {Object.keys(unseen).length > 0 && <span className="unseen" title="Há respostas por ver" />}
          </aside>
        )}
        <aside className="side" hidden={!sideOpen}>
          <div className="side-head">
            <span>Projetos</span>
            <span className="side-actions">
              <button className="link" disabled={!connected} onClick={() => setNewProject(prev => prev ?? { links: [], external: {} })} title="Novo projeto">
                + novo
              </button>
              <button className="icon-btn" onClick={() => setSide(false)} title="Recolher o painel (Ctrl+B)" aria-label="Recolher o painel">
                <IconSidebar />
              </button>
            </span>
          </div>
          {newProject !== null && (
            <div className="new-project">
              <RenameInput className="" initial="" maxLength={80} label="Nome do projeto novo" placeholder="Nome do projeto" onDone={(name) => void createProject(name)} onCancel={() => setNewProject(null)} />
              {projects.length > 0 && (
                <div className="mem-pick" onMouseDown={(e) => e.preventDefault() /* o nome não perde o foco (gravava ao sair) */}>
                  <span className="muted">Ler memória de:</span>
                  {projects.map((p) => (
                    <label key={p.id}>
                      <input
                        type="checkbox"
                        checked={newProject.links.includes(p.id)}
                        onChange={(e) => {
                          const links = e.target.checked ? [...newProject.links, p.id] : newProject.links.filter(x => x !== p.id);
                          setNewProject({ ...newProject, links });
                        }}
                      />
                      {p.name}
                    </label>
                  ))}
                </div>
              )}
              {connected && externalClient && externalClient === client && (
                <ProjectExternalPicker client={externalClient} picks={newProject.external} fail={fail}
                  onChange={external => setNewProject({ ...newProject, external })} />
              )}
            </div>
          )}
          <div className="side-list">
            {projects.map((p) => (
              <div key={p.id} className="project">
                <div className="row">
                  <button
                    className="icon-btn expand"
                    aria-expanded={expanded.has(p.id)}
                    aria-label={`${expanded.has(p.id) ? 'Recolher' : 'Expandir'} o projeto ${p.name}`}
                    title={expanded.has(p.id) ? 'Recolher o projeto' : 'Expandir o projeto'}
                    onClick={() => expanded.has(p.id) ? setExpanded(ids => withExpanded(ids, p.id, false)) : expandProject(p.id)}
                  >
                    <IconChevron />
                  </button>
                  {renamingProject === p.id ? (
                    <RenameInput className="side-rename" initial={p.name} maxLength={80} label="Nome do projeto" onDone={(n) => void renameProject(p.id, n)} onCancel={() => setRenamingProject(null)} />
                  ) : (
                    <button
                      className={'item project-name' + (p.id === projectId ? ' sel' : '') + (dropOn === p.id ? ' drop' : '')}
                      onClick={() => openChat(p.id, null)}
                      onDoubleClick={() => connected && setRenamingProject(p.id)}
                      title={`Abrir ${p.name}. Duplo clique para mudar o nome. Arrasta uma conversa para aqui para a mover.`}
                      onDragOver={(e) => {
                        if (!dragged.current || p.id === dragged.current.project || !e.dataTransfer.types.includes(DRAG_SESSION)) return;
                        e.preventDefault();
                        e.dataTransfer.dropEffect = 'move';
                        if (dropOn !== p.id) setDropOn(p.id);
                      }}
                      onDragLeave={() => setDropOn((d) => (d === p.id ? null : d))}
                      onDrop={(e) => {
                        setDropOn(null);
                        const s = dragged.current;
                        if (s && s.id === e.dataTransfer.getData(DRAG_SESSION) && p.id !== s.project) {
                          e.preventDefault();
                          void moveSession(s, p.id);
                        }
                      }}
                    >
                      {projectUnseen(unseen, p.id) > 0 && <span className="unseen" title={projectUnseen(unseen, p.id) === 1 ? 'Tem 1 resposta por ver' : `Tem ${projectUnseen(unseen, p.id)} respostas por ver`} />}
                      <span className="title">{p.name}</span>
                      {(p.id !== projectId || !expanded.has(p.id)) && projectActive(p.id) && <span className="running" title="Tem conversas a correr" />}
                    </button>
                  )}
                  {renamingProject !== p.id && (
                    <button className="del edit" disabled={!connected} onClick={() => setRenamingProject(p.id)} title="Mudar o nome do projeto" aria-label={`Mudar o nome do projeto ${p.name}`}>
                      <IconPencil />
                    </button>
                  )}
                  <button className="del" disabled={!connected || projectActive(p.id)} onClick={() => deleteProject(p)} title="Remover o projeto e as suas conversas" aria-label={`Remover o projeto ${p.name}`}>
                    ×
                  </button>
                </div>
                {expanded.has(p.id) && (
                  <div className="sessions">
                    <button className={'item new' + (p.id === projectId && sessionId === null && !active(current) ? ' sel' : '')} onClick={() => openChat(p.id, null)}>
                      + Nova conversa
                    </button>
                    {unlisted.get(p.id)?.map(([k, c]) => (
                      <div key={k} className="row">
                        <button className={'item session' + (k === viewKey ? ' sel' : '')} onClick={() => openChat(p.id, k)} title={c.title}>
                          <span className="title">{c.title || 'Conversa nova'}</span>
                          <span className="running" title="A correr" />
                        </button>
                      </div>
                    ))}
                    {lists.get(p.id)?.map((s) => renaming?.side && renaming.id === s.id ? (
                      <div key={s.id} className="row">
                        <RenameInput className="side-rename" initial={renaming.title} onDone={t => void renameSession(s, t)} onCancel={() => setRenaming(null)} />
                      </div>
                    ) : (
                      <div key={s.id} className="row">
                        <button
                          className={'item session' + (s.id === sessionId ? ' sel' : '')}
                          onClick={() => openChat(p.id, s.id)}
                          title={projects.length > 1 ? `${s.title}\n(arrasta para outro projeto para a mover)` : s.title}
                          draggable={connected && projects.length > 1 && !active(chats.current.get(s.id)) && !(chats.current.get(s.id)?.remoteUrl ?? s.remote?.url)}
                          onDragStart={(e) => {
                            dragged.current = s;
                            e.dataTransfer.setData(DRAG_SESSION, s.id);
                            e.dataTransfer.effectAllowed = 'move';
                          }}
                          onDragEnd={() => {
                            dragged.current = null;
                            setDropOn(null);
                          }}
                        >
                          {s.id in unseen && <span className="unseen" title="Resposta por ver" />}
                          <span className="title">{s.title || 'Conversa'}</span>
                          {s.engine === 'codex' && (
                            <span className="engine-mark" title="Conversa com o Codex">
                              Codex
                            </span>
                          )}
                          {(chats.current.get(s.id)?.remoteUrl ?? s.remote?.url) && (
                            <span className="remote-mark" title="Controlo remoto ligado: aberta no telemóvel e no claude.ai">
                              <IconPhone />
                            </span>
                          )}
                          {sharesOf(s.id).length > 0 && (
                            <span className="remote-mark" title="Tem um link de coworking em vigor">
                              <IconPeople />
                            </span>
                          )}
                          {active(chats.current.get(s.id)) ? <span className="running" title="A correr" /> : <span className="when">{fmtWhen(s.updated)}</span>}
                        </button>
                        <button className="del edit" disabled={!connected} onClick={() => startRename(s, true)} title="Mudar o nome da conversa" aria-label={`Mudar o nome da conversa ${s.title || ''}`}>
                          <IconPencil />
                        </button>
                        <button className="del" disabled={!connected || active(chats.current.get(s.id))} onClick={() => deleteSession(s)} title="Remover a conversa" aria-label={`Remover a conversa ${s.title || ''}`}>
                          ×
                        </button>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            ))}
            {projects.length === 0 && <div className="muted pad">{connected ? 'Ainda não há projetos.' : 'Liga-te para ver os projetos.'}</div>}
          </div>
        </aside>

        <main className="main">
          {!connected && (
            <div className="banner">
              {!agent.running ? (
                <>
                  <span>{agent.error ?? 'O agent local não está a correr.'}</span>
                  <button className="secondary" onClick={() => setSettingsAt('ligacao')}>
                    Abrir definições
                  </button>
                </>
              ) : (
                <span>
                  {reconnecting
                    ? `A ligação caiu. O COMPILOT está a tentar de novo sozinho${link.attempts ? ` (${link.attempts} tentativa${link.attempts === 1 ? '' : 's'} falhada${link.attempts === 1 ? '' : 's'})` : ''}; «Desligar» para de tentar.${link.last_error ? ` Último erro: ${link.last_error}` : ''}`
                    : `Desligado. Carrega em «${connectLabel}» para começar.`}
                </span>
              )}
            </div>
          )}

          {settingsAt && settings ? (
            <SettingsPage
              section={settingsAt}
              onSection={setSettingsAt}
              hidden={memEnabled ? [] : ['memoria', 'memrelay', 'assessment']}
              external={connected && !!externalClient && externalClient === client}
              pending={memPending}
              adminControl={adminControl}
              settings={settings}
              copilot={copilot}
              client={client}
              connected={connected}
              codex={codex}
              onSave={saveSettings}
              onClose={() => setSettingsAt(null)}
              live={{
                atividade: activityView,
                variaveis: (
                  <EnvView
                    api={api}
                    client={client}
                    connected={connected}
                    projects={projects}
                    onRestartAgent={() => void api.restartAgent().then(() => note('Agent reiniciado: já vê as variáveis novas. Se a ligação caiu, volta a ligar.'), fail)}
                  />
                ),
                assessment: (
                  <AssessmentView
                    api={api}
                    client={client}
                    connected={connected}
                    projects={projects}
                    codex={codex}
                    onRestartAgent={() => void api.restartAgent().then(() => note('Agent reiniciado: já vê as variáveis novas. Se a ligação caiu, volta a ligar.'), fail)}
                  />
                ),
                memoria: (
            <MemoryView
              client={client}
              connected={connected}
              projects={projects}
              projectId={projectId}
              onProject={(p) => setProjects((ps) => ps.map((x) => (x.id === p.id ? p : x)))}
              review={review}
              startReview={memStart}
              fail={fail}
            />
                ),
                planos: (
            <PlansView
              client={client}
              connected={connected}
              roots={folderChoices}
              projects={projects}
              projectId={projectId}
              sessionId={sessionId}
              sessionTitle={session?.title ?? ''}
              model={model}
              effort={effort}
              defaultExecutor={settings?.executor ?? 'claude'}
              copilot={copilot.installed}
              focus={focusPlan}
              subscribe={subscribePlans}
              fail={fail}
            />
                ),
              }}
            />
          ) : (
            <>
          <div className="chat-head">
            {project ? (
              <div className="chat-line">
                <strong title={project.name}>{project.name}</strong>
                {/* As chaves têm de ser diferentes da do AgentsBadge, mais abaixo: com duas iguais o React deixava a caixa presa no ecrã. */}
                {session && !forkOf && renaming?.id === session.id && !renaming.side ? (
                  <RenameInput key={'nome:' + renaming.id} initial={renaming.title} onDone={(t) => void renameSession(session, t)} onCancel={() => setRenaming(null)} />
                ) : (
                  <span className="muted title" title={chatTitle} onDoubleClick={() => session && !forkOf && connected && startRename(session)}>
                    {chatTitle}
                  </span>
                )}
                {session && !forkOf && renaming?.id !== session.id && (
                  <button className="icon-btn" onClick={() => startRename(session)} disabled={!connected} title="Mudar o nome da conversa (também no claude.ai, se estiver em controlo remoto)" aria-label="Mudar o nome da conversa">
                    <IconPencil />
                  </button>
                )}
                {sessionId && !forkOf && <FilesButton key={sessionId} session={sessionId} connected={connected && !settings?.locked}
                  active={busy || !!current?.remoteUrl} open={() => setFilesSession(sessionId)} />}
                {session && !forkOf && projects.length > 1 && (
                  <span className="move-wrap">
                    <button
                      className={'icon-btn' + (showMove ? ' on' : '')}
                      onClick={() => setShowMove(open => !open)}
                      disabled={!connected || busy || !!current?.remoteUrl}
                      title={current?.remoteUrl ? 'Desliga o controlo remoto para mover a conversa' : busy ? 'Espera que o pedido acabe para mover a conversa' : 'Mover a conversa para outro projeto'}
                      aria-label="Mover a conversa para outro projeto"
                      aria-expanded={showMove}
                    >
                      <IconMove />
                    </button>
                    {showMove && (
                      <div className="menu" role="menu" onMouseLeave={() => setShowMove(false)}>
                        <div className="menu-title">Mover para</div>
                        {projects
                          .filter((p) => p.id !== projectId)
                          .map((p) => (
                            <button key={p.id} role="menuitem" className="menu-item" onClick={() => void moveSession(session, p.id)}>
                              {p.name}
                            </button>
                          ))}
                      </div>
                    )}
                  </span>
                )}
                {engine === 'codex' && (
                  <span className="engine-tag" title="Esta conversa é com o Codex CLI do hub. Não tem controlo remoto, bifurcação nem mensagens a meio do pedido.">
                    Codex
                  </span>
                )}
                {session && !forkOf && engine !== 'codex' && (
                  <button className="icon-btn fork" onClick={startFork} disabled={busy} aria-label="Bifurcar a conversa" title="Bifurcar a conversa (fork) para continuar numa cópia nova">
                    <IconFork />
                  </button>
                )}
                {session && !forkOf && engine !== 'codex' && (
                  <span className={'remote' + (current?.remoteUrl ? ' on' : '') + (remoteBusy ? ' wait' : '')}>
                    <button
                      className="icon-btn pill"
                      aria-label={remoteBusy ? 'A ligar…' : current?.remoteUrl ? 'Desligar o controlo remoto' : 'Ligar o controlo remoto'}
                      aria-pressed={!!current?.remoteUrl}
                      onClick={() => void toggleRemote()}
                      disabled={!connected || remotePending !== null || (busy && !current?.remoteTurn)}
                      title={
                        current?.remoteUrl
                          ? 'Controlo remoto ligado: esta conversa está aberta na app do Claude e no claude.ai. Carrega para desligar.'
                          : 'Ligar o controlo remoto para continuar no telemóvel (app do Claude, separador Code) ou no claude.ai. O hub mantém um processo do Claude vivo para esta conversa.'
                      }
                    >
                      {remoteBusy ? <span className="spin" /> : <IconPhone />}
                    </button>
                    {current?.remoteUrl && (
                      <>
                        <button className="icon-btn" onClick={() => void api.openBrowser(current.remoteUrl)} title="Abrir a conversa no claude.ai (no Browser do COMPILOT)" aria-label="Abrir no claude.ai">
                          <IconExternal />
                        </button>
                        <button
                          className="icon-btn"
                          onClick={() => {
                            const url = current.remoteUrl ?? '';
                            navigator.clipboard.writeText(url).then(() => note('Link copiado.'), fail);
                          }}
                          title={`Copiar o link: ${current.remoteUrl}`}
                          aria-label="Copiar o link"
                        >
                          <IconCopy />
                        </button>
                      </>
                    )}
                  </span>
                )}
                {session && !forkOf && connected && cowork && (cowork.enabled || cowork.shares.length > 0) && (
                  <span className={'remote' + (sharesOf(session.id).length ? ' on' : '')}>
                    <button
                      className="icon-btn pill"
                      aria-label={coworkLabel(sharesOf(session.id))}
                      onClick={() => setShowCowork(true)}
                      title={coworkLabel(sharesOf(session.id)) + (sharesOf(session.id).length ? ' · Carrega para copiar o link, ver quem está ligado ou revogar.' : ' · Cria um link secreto com password para abrir esta conversa noutro computador ou no telemóvel.')}
                    >
                      <IconPeople />
                      {sharesOf(session.id).some((s) => s.guests.length) && <span className="live" />}
                    </button>
                  </span>
                )}
                <AgentsBadge key={'agentes:' + viewKey} agents={current?.agents ?? NO_AGENTS} />
              </div>
            ) : (
              <span className="muted">Sem projeto escolhido</span>
            )}
            {settings && project && (
              <div className="chat-line chat-details">
                <span className="folder" title="Pasta principal do projeto nesta máquina: é o ponto de partida do COMPILOT (caminhos relativos, comandos, planos). Não é um limite: ele pode ir a outras pastas.">
                  <span className="muted">Pasta</span>
                  {folderChoices.length > 0 ? (
                    <FolderSelect folder={folder} choices={folderChoices} onChange={setFolder} />
                  ) : (
                    <span className="muted">nenhuma: o COMPILOT não vê ficheiros</span>
                  )}
                  <button className="link" onClick={() => void pickFolder()}>
                    escolher…
                  </button>
                </span>
                <UsageLine accounts={usage.accounts ?? review.accounts ?? []} usage={usage.usage} />
                {memEnabled && !forkOf && projects.length > 1 && (
                  <MemoryLinks key={viewKey} projects={projects} projectId={projectId} links={memLinks} own={memOwn} disabled={!!session && !connected} onChange={(l) => void setChatMemory(l)} />
                )}
              </div>
            )}
          </div>

          <div className="messages" ref={scroller} onScroll={onScroll}>
            {loadingHistory && <div className="muted center">A carregar a conversa…</div>}
            {!loadingHistory && messages.length === 0 && (
              <div className="empty">
                {project ? (
                  <>
                    <h1>{session ? session.title : 'Nova conversa'}</h1>
                    <p>O pedido segue cifrado até ao hub. A conversa fica guardada lá, neste projeto.</p>
                  </>
                ) : (
                  <p>{connected ? 'Cria ou escolhe um projeto à esquerda.' : 'Liga-te ao hub para começar.'}</p>
                )}
              </div>
            )}
            {hidden > 0 && (
              <div className="earlier">
                <button
                  className="secondary"
                  onClick={() => {
                    // Mantém à vista a mensagem que lá estava, apesar das que entram por cima.
                    const el = scroller.current;
                    const before = el ? el.scrollHeight - el.scrollTop : 0;
                    showMore();
                    requestAnimationFrame(() => el && (el.scrollTop = el.scrollHeight - before));
                  }}
                >
                  Mostrar {Math.min(PAGE, hidden)} mensagens anteriores
                </button>
                <span className="muted">{hidden} por mostrar</span>
              </div>
            )}
            <EngineCtx.Provider value={engine}>
              <AgentsCtx.Provider value={current?.agents ?? NO_AGENTS}>
                <ImageLoaderCtx.Provider value={loadImage}>
                  {messages.slice(hidden).map((m, i) => (
                    <MessageView key={hidden + i} m={m} />
                  ))}
                </ImageLoaderCtx.Provider>
              </AgentsCtx.Provider>
            </EngineCtx.Provider>
          </div>

          <Composer
            disabled={!connected || !project}
            placeholder={!connected ? 'Desligado' : !project ? 'Escolhe um projeto' : `Escreve ao ${engine === 'codex' ? 'Codex' : 'COMPILOT'}…  ( / para comandos, Shift+Enter muda de linha )`}
            busy={busy}
            options={options}
            setOptions={setOptions}
            defaultModel={settings?.defaultModel ?? ''}
            defaultEffort={settings?.defaultEffort ?? ''}
            engine={engine}
            engineFixed={startedEngine !== null}
            codex={codex}
            canFork={!!sessionId && !forkOf && !busy && engine !== 'codex'}
            workflow={workflow}
            setWorkflow={setWorkflow}
            copilot={copilot.installed}
            onFork={startFork}
            onNew={() => project && openChat(project.id, null)}
            onSend={(prompt, atts) => void send(prompt, atts)}
            onCancel={cancel}
            onArtifact={(url) => void openArtifact(url)}
            queue={(current?.queue ?? []).map((q) => ({ id: q.id, prompt: short(q.prompt, 120), files: q.atts.length }))}
            onUnqueue={unqueue}
          />
            </>
          )}
        </main>

      </div>

      {toast && (
        <div className={'toast ' + toast.kind} role={toast.kind === 'error' ? 'alert' : 'status'} onClick={() => setToast(null)}>
          {toast.kind === 'info' ? <IconCheck /> : <IconAlert />}
          <span>{toast.text}</span>
        </div>
      )}
      {showCowork && client && session && cowork && (
        <CoworkDialog client={client} session={session.id} title={session.title} list={cowork} owner={shareOwner(session)} onClose={() => setShowCowork(false)} note={note} fail={fail} />
      )}
      {filesSession && <FilesPanel session={filesSession} connected={connected} active={busy || !!current?.remoteUrl} locked={!!settings?.locked} close={() => setFilesSession(null)} />}
      {settings?.locked && <LockScreen api={api} settings={settings} onUnlocked={setSettings} />}
    </div>
  );
}

createRoot(document.getElementById('root')!).render(<App />);
