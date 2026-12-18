import type { Project, Session } from './agent';

export function restoreExpanded(saved: string | null, projects: Project[], selected: string | null): Set<string> {
  let ids: unknown;
  try {
    ids = JSON.parse(saved ?? '[]');
  } catch {
    // Mesmo sem uma lista válida, mostra o projeto da conversa aberta.
  }
  const known = new Set(projects.map(p => p.id));
  const expanded = new Set<string>(Array.isArray(ids) ? ids.filter(id => known.has(id)) : []);
  if (selected && known.has(selected)) expanded.add(selected);
  return expanded;
}

export function withExpanded(ids: Set<string>, pid: string, open: boolean): Set<string> {
  if (ids.has(pid) === open) return ids;
  const next = new Set(ids);
  if (open) next.add(pid);
  else next.delete(pid);
  return next;
}

export type ProjectSessions = Map<string, Session[]>;

export function patchSession(lists: ProjectSessions, pid: string, sid: string, changes: Partial<Session>): ProjectSessions {
  const list = lists.get(pid);
  if (!list?.some(s => s.id === sid)) return lists;
  return new Map(lists).set(pid, list.map(s => s.id === sid ? { ...s, ...changes } : s));
}

/** Atualiza as duas listas de uma vez. Sem destino, a conversa foi apagada. */
export function moveInLists(lists: ProjectSessions, session: Session, to?: string): ProjectSessions {
  const { id, project } = session;
  const from = lists.get(project) ?? [];
  const next = new Map(lists).set(project, from.filter(s => s.id !== id));
  if (to) {
    const moved = from.find(s => s.id === id) ?? session;
    next.set(to, [{ ...moved, project: to }, ...(lists.get(to) ?? []).filter(s => s.id !== id)]);
  }
  return next;
}

/** Inclui as chaves provisórias e os pedidos que já ganharam id mas ainda não vêm do hub. */
export function unlistedChats<T extends { project: string; busy: boolean; queue: unknown[] }>(chats: Map<string, T>, lists: ProjectSessions) {
  const result = new Map<string, [string, T][]>();
  for (const [key, chat] of chats) {
    if (!chat.busy && !chat.queue.length) continue;
    if (lists.get(chat.project)?.some(s => s.id === key)) continue;
    const group = result.get(chat.project) ?? [];
    group.push([key, chat]);
    result.set(chat.project, group);
  }
  return result;
}

/** Conserva as duas pontas do caminho conforme o espaço disponível no seletor. */
export function shortPath(path: string, fits: (text: string) => boolean): string {
  if (fits(path)) return path;
  const chars = Array.from(path);
  const shorten = (n: number) => chars.slice(0, Math.floor(n / 2)).join('') + '…' + chars.slice(chars.length - Math.ceil(n / 2)).join('');
  let lo = 0, hi = chars.length;
  while (hi - lo > 1) {
    const mid = Math.floor((lo + hi) / 2);
    if (fits(shorten(mid))) lo = mid;
    else hi = mid;
  }
  return shorten(lo);
}
