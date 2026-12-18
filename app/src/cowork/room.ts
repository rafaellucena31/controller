// O estado da conversa do lado do convidado, construído só com o que o hub
// envia por guest.watch: assim todos os dispositivos veem a mesma coisa, venha
// o pedido do COMPILOT, de outro link ou do telemóvel.
import { settleAgents, type AgentRun } from '../renderer/agents';
import { EVENT_PREFIX } from '../shared';
import { appendText, applyClaudeEvent, closeReply, replayText, splitForInject, textMsg, tidyPrompt, type Att, type Msg } from '../renderer/chat';

export interface RoomState {
  title: string;
  /** A máquina do dono está ligada. */
  online: boolean;
  guests: number;
  model: string;
  effort: string;
}

export class Room {
  state: RoomState = { title: '', online: false, guests: 1, model: '', effort: '' };
  msgs: Msg[] = [];
  agents: AgentRun[] = [];
  busy = false;
  loaded = false;
  error = '';
  /** Chamado sempre que algo muda. */
  changed: () => void = () => {};
  /** A conversa ficou livre para o pedido seguinte. */
  onFree: () => void = () => {};

  private turn = ''; // pedido em curso (fora do controlo remoto)
  private seen = 0; // eventos dele já recebidos
  private live = false;
  private sent: { prompt: string; atts: Att[] }[] = []; // enviados daqui, à espera de aparecerem

  resume(): { turn?: string; from?: number } {
    return this.turn ? { turn: this.turn, from: this.seen } : {};
  }

  /** Guarda os anexos de um pedido daqui, para os mostrar quando ele aparecer na conversa. */
  remember(prompt: string, atts: Att[]): void {
    if (atts.length) this.sent = [...this.sent.slice(-9), { prompt, atts }];
  }

  private user(text: string, by?: string): Msg {
    const m = textMsg('user', tidyPrompt(text), by);
    const i = this.sent.findIndex((s) => s.prompt.trim() === text.trim());
    if (i < 0) return m;
    const [s] = this.sent.splice(i, 1);
    return { ...m, attachments: s.atts.map((a) => ({ name: a.name, url: a.url })) };
  }

  /** Muda a resposta em curso (cria-a, se ainda não houver). */
  private reply = (fn: (m: Msg) => Msg): void => {
    const last = this.msgs[this.msgs.length - 1];
    const open = last?.role === 'assistant' && last.streaming;
    const msgs = open ? this.msgs.slice() : [...this.msgs, { role: 'assistant' as const, parts: [], streaming: true }];
    msgs[msgs.length - 1] = fn(msgs[msgs.length - 1]);
    this.msgs = msgs;
    this.busy = true;
  };

  private setAgents = (fn: (l: AgentRun[]) => AgentRun[]): void => {
    this.agents = fn(this.agents);
  };

  /** Fecha a resposta em curso, se houver. */
  private close(fn: (m: Msg) => Msg): void {
    this.msgs = this.msgs.map((m) => (m.streaming ? { ...fn(m), streaming: false } : m));
  }

  private free(keepAgents: boolean): void {
    this.busy = false;
    this.agents = settleAgents(this.agents, keepAgents);
    this.onFree();
  }

  event(ev: any): void {
    switch (ev?.type) {
      case 'cowork_state':
        this.state = { title: ev.title ?? '', online: !!ev.online, guests: ev.guests ?? 1, model: ev.model ?? '', effort: ev.effort ?? '' };
        break;
      case 'cowork_history':
        this.msgs = (ev.messages ?? []).filter((m: any) => m.text?.trim()).map((m: any) => textMsg(m.role, m.role === 'user' ? tidyPrompt(m.text) : m.text));
        this.agents = [];
        this.turn = '';
        this.live = false;
        this.loaded = true;
        this.error = '';
        if (this.busy) this.free(false);
        break;
      case 'cowork_error':
        this.error = ev.error ?? 'Não consegui ler a conversa.';
        this.loaded = true;
        break;
      case 'cowork_turn':
        this.turn = ev.turn;
        this.seen = 0;
        this.msgs = [...this.msgs, this.user(ev.prompt ?? '', ev.by), { role: 'assistant', parts: [], streaming: true }];
        this.busy = true;
        break;
      case 'cowork_end': {
        const r = ev.result;
        this.close((m) => (ev.error ? { ...m, error: ev.error } : closeReply(m, r?.text ?? '', !!r?.is_error)));
        this.turn = '';
        this.free(false);
        break;
      }
      case EVENT_PREFIX + 'remote':
        this.live = ev.state === 'on';
        if (this.live && ev.busy) this.reply((m) => m);
        else if (!this.live && this.busy) {
          this.close((m) => m);
          this.free(false);
        }
        break;
      default:
        if (this.turn) this.seen = ev?.type === EVENT_PREFIX + 'gap' && typeof ev.next === 'number' ? ev.next : this.seen + 1;
        this.inside(ev);
    }
    this.changed();
  }

  /** Um evento do Claude ou do Codex (ou do hub, a meio de um pedido). */
  private inside(ev: any): void {
    if (ev?.type === EVENT_PREFIX + 'session') return;
    if (ev?.type === EVENT_PREFIX + 'gap') {
      this.reply((m) => appendText(m, '\n\n_(parte desta resposta já não está no hub; abre a página de novo no fim para a ver inteira)_\n\n'));
    } else if (ev?.type === EVENT_PREFIX + 'inject') {
      this.msgs = splitForInject(this.msgs, this.user(ev.prompt ?? '', ev.by));
    } else if (this.live && ev?.type === 'user' && ev.isReplay) {
      // Em controlo remoto todas as mensagens chegam repetidas pelo Claude. As que
      // ninguém escreveu (o aviso de uma tarefa que acabou) não se mostram.
      if (ev.parent_tool_use_id || (ev.origin && ev.origin.kind !== 'human')) return;
      const text = replayText(ev.message?.content);
      if (!text) return;
      this.msgs = splitForInject(this.msgs, this.user(text));
      this.busy = true;
    } else if (this.live && ev?.type === 'result') {
      this.close((m) => closeReply(m, ev.result ?? '', !!ev.is_error));
      this.free(true);
    } else if (ev?.type === 'system' && ev.subtype === 'session_title_changed') {
      if (typeof ev.title === 'string') this.state = { ...this.state, title: ev.title };
    } else {
      applyClaudeEvent(ev, this.reply, this.setAgents);
    }
  }
}
