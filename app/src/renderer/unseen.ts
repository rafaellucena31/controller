// Respostas por ver: a conversa cujo pedido acabou sem estar à vista fica com
// um ponto verde na lista, que sobe ao projeto dela, até ser aberta.
//
//   pedido acaba ──► a conversa está aberta e a janela tem o foco? ──► vista
//                                     │ não
//                                     ▼
//                   por ver (ponto verde) até se abrir a conversa

/** Chave da conversa → projeto dela. */
export type Unseen = Readonly<Record<string, string>>;

/** Quantas se guardam no máximo: as apagadas noutra máquina nunca se abrem. */
export const UNSEEN_CAP = 300;

/** O pedido da conversa acabou; seen diz se a resposta apareceu à frente de quem usa. */
export function markUnseen(u: Unseen, key: string, project: string, seen: boolean): Unseen {
  if (seen || !key || u[key] === project) return u;
  const next: Record<string, string> = { ...u };
  delete next[key]; // a mais recente fica no fim
  next[key] = project;
  const keys = Object.keys(next);
  for (const old of keys.slice(0, Math.max(0, keys.length - UNSEEN_CAP))) delete next[old];
  return next;
}

/** A conversa foi aberta (ou apagada): deixa de estar por ver. */
export function clearUnseen(u: Unseen, key: string): Unseen {
  if (!(key in u)) return u;
  const next: Record<string, string> = { ...u };
  delete next[key];
  return next;
}

/** A conversa ganhou id no hub, ou mudou de projeto (project dado). */
export function moveUnseen(u: Unseen, old: string, key: string, project?: string): Unseen {
  if (!(old in u) || !key) return u;
  const to = project ?? u[old];
  if (old === key && to === u[old]) return u;
  const next: Record<string, string> = {};
  for (const [k, p] of Object.entries(u)) next[k === old ? key : k] = k === old ? to : p;
  return next;
}

/** O projeto foi apagado: as conversas dele saem. */
export function dropUnseenProject(u: Unseen, project: string): Unseen {
  const keep = Object.entries(u).filter(([, p]) => p !== project);
  return keep.length === Object.keys(u).length ? u : Object.fromEntries(keep);
}

/** O projeto tem conversas com resposta por ver. */
export function projectUnseen(u: Unseen, project: string): number {
  return Object.values(u).filter((p) => p === project).length;
}

/** O que ficou guardado da última vez; o que não se perceber conta como nada. */
export function parseUnseen(raw: string | null): Unseen {
  try {
    const o: unknown = JSON.parse(raw ?? '{}');
    if (!o || typeof o !== 'object' || Array.isArray(o)) return {};
    const pairs = Object.entries(o).filter(([k, p]) => k !== '' && typeof p === 'string' && p !== '');
    return Object.fromEntries(pairs.slice(-UNSEEN_CAP)) as Unseen;
  } catch {
    return {};
  }
}
