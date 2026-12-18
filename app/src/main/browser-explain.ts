// Traduz os erros do túnel do browser (as mensagens do controller-agent) para
// o que aconteceu e o que fazer. O texto original fica sempre no registo e na
// página de erro: isto só acrescenta a explicação.

export interface Problem {
  /** O que aconteceu, numa frase. */
  title: string;
  /** O que fazer. */
  hint: string;
  /** Etiqueta curta para o registo (e para a skill de diagnóstico). */
  code: string;
}

const RULES: { re: RegExp; p: Problem }[] = [
  {
    re: /Falta configurar|Falta o endereço do hub|Indica o nome ou IP do hub/i,
    p: { code: 'config', title: 'O COMPILOT ainda não tem a ligação configurada.', hint: 'Abre «Ligação» nas Definições e confirma os dados do hub e a password do link.' },
  },
  {
    re: /Não consegui lançar o agent/i,
    p: { code: 'agent', title: 'O programa que liga o browser ao hub (controller-agent) não arrancou.', hint: 'Reinstala o COMPILOT. Se voltar a acontecer, vê se o antivírus bloqueou o controller-agent.exe.' },
  },
  {
    re: /token recusado/i,
    p: { code: 'relay-token', title: 'O relay recusou o token.', hint: 'O token do relay nas Definições não é o deste relay. Copia-o de novo.' },
  },
  {
    re: /certificado não confere com o pin|não apresentou certificado/i,
    p: { code: 'relay-pin', title: 'O certificado do relay não é o esperado.', hint: 'O relay mudou de certificado, ou há alguém no meio da ligação. Confirma o endereço do relay antes de continuar.' },
  },
  {
    re: /ninguém à escuta/i,
    p: {
      code: 'hub-offline',
      title: 'O relay respondeu, mas o hub não está ligado a ele.',
      hint: 'O hub está desligado, ou ligado a outro relay ou a outra sala. No log do hub, a linha «relay» diz onde está; a sala tem de ser a das Definições.',
    },
  },
  {
    re: /demasiadas tentativas|sala cheia/i,
    p: { code: 'relay-limit', title: 'O relay está a recusar ligações por excesso de tentativas.', hint: 'Espera um minuto e carrega em «Tentar de novo».' },
  },
  {
    re: /autenticação no hub falhou/i,
    p: { code: 'hub-password', title: 'O hub recusou a password do link.', hint: 'A password do link nas Definições não é a deste hub. Escreve-a de novo.' },
  },
  {
    re: /não aceitou o túnel|--tunnel/i,
    p: {
      code: 'hub-no-tunnel',
      title: 'O hub está ligado, mas não tem o browser ligado.',
      hint: 'O hub tem de correr com a opção --tunnel. Os instaladores do kit já a põem; se o hub foi instalado com outras opções, junta-a e reinicia o hub.',
    },
  },
  {
    re: /x509|certificate|tls:|handshake failure|remote error/i,
    p: {
      code: 'relay-tls',
      title: 'A ligação segura ao relay foi intercetada ou recusada.',
      hint: 'Há na rede um proxy que inspeciona HTTPS (por exemplo o Zscaler) ou uma firewall. Experimenta o relay de reserva, ou outra rede.',
    },
  },
  {
    re: /no such host|lookup .* (server misbehaving|no such host)|getaddrinfo|dns/i,
    p: { code: 'relay-dns', title: 'Esta rede não encontra o endereço do relay (DNS).', hint: 'O DNS da rede bloqueia ou não conhece o nome. Experimenta o relay de reserva, ou outra rede.' },
  },
  {
    re: /bad handshake|unexpected status|403|forbidden|407|proxy authentication/i,
    p: {
      code: 'relay-blocked',
      title: 'Um proxy ou firewall da rede bloqueou a ligação ao relay.',
      hint: 'A rede não deixa passar WebSocket para este endereço. Experimenta o relay de reserva, ou outra rede.',
    },
  },
  {
    re: /refused|recusad|unreachable|timeout|timed out|deadline|connectex|i\/o timeout|reset by peer|EOF/i,
    p: { code: 'relay-unreachable', title: 'Não foi possível chegar ao relay.', hint: 'A rede ou uma firewall não deixa passar para o relay (porta 443). Experimenta outra rede ou o relay de reserva.' },
  },
  {
    re: /não respondeu a tempo/i,
    p: { code: 'hub-timeout', title: 'O hub não respondeu em 60 segundos.', hint: 'A rede está lenta ou o hub está ocupado. Carrega em «Tentar de novo»; se repetir, vê o registo.' },
  },
];

/** O que quer dizer um erro do túnel (ou um genérico, se não se reconhecer). */
export function explainTunnel(raw: string, direct: boolean): Problem {
  for (const r of RULES) {
    if (!r.re.test(raw)) continue;
    if (direct && r.p.code.startsWith('relay-')) {
      return { code: 'hub-unreachable', title: 'Não foi possível ligar diretamente ao hub.', hint: 'Confirma o endereço e a porta nas Definições e se o hub está à escuta na rede local.' };
    }
    return r.p;
  }
  return { code: 'unknown', title: 'Não foi possível ligar o browser ao hub.', hint: 'O motivo está abaixo e no registo do browser.' };
}

/** Porque é que o hub não abriu um site, a partir da linha do proxy. */
export function explainSite(raw: string): string {
  if (/recusou o destino/i.test(raw)) return 'o hub recusou este destino (rede local ou porta não permitida)';
  if (/no such host|lookup/i.test(raw)) return 'o hub não encontrou este site (DNS do hub)';
  if (/refused/i.test(raw)) return 'o site recusou a ligação do hub';
  if (/timeout|deadline/i.test(raw)) return 'o site não respondeu ao hub a tempo';
  if (/sem ligação de túnel/i.test(raw)) return 'o túnel ao hub caiu';
  return raw;
}
