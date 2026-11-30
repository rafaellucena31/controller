# Prompt: instalar o controller-relay no servidor Linux e abrir a porta

Copia o texto abaixo para o agente (ou pessoa) que administra o servidor Linux na Hetzner. Antes, põe o binário `bin/linux/controller-relay` nesse servidor (por exemplo em `/root/controller-relay`), porque o agente não tem acesso a este repositório.

---

Preciso que instales neste servidor Linux um serviço chamado `controller-relay` e que abras **uma única porta** para ele. Hoje todas as portas estão fechadas ao exterior e a máquina só é acessível por VPN. Isso deve continuar assim para tudo o resto.

## O que é o serviço (para avaliares o risco)

- Um binário Go único, estático, sem dependências. Já está neste servidor em `/root/controller-relay` (se não estiver, para e pede-mo).
- Fala WebSocket sobre TLS. Exige um token secreto em todas as ligações e bloqueia por 10 minutos um IP que falhe o token 10 vezes.
- Só emparelha duas ligações e copia bytes entre elas. O conteúdo vai cifrado ponta a ponta, por isso o relay não o consegue ler, não executa comandos e não dá acesso a este servidor.
- Corre com utilizador dinâmico do systemd, sem privilégios, só com `CAP_NET_BIND_SERVICE` para poder usar a porta 443.

## Passo 1: confirmar antes de mexer

1. Que nada está a escutar na 443: `ss -ltnp | grep ':443 '`. Se houver um servidor web ou proxy (nginx, Caddy, Traefik) nessa porta, **para e diz-me**. Nesse caso o relay tem de ficar atrás desse proxy e a decisão é minha.
2. A versão do systemd (`systemctl --version`): tem de ser 247 ou mais recente, por causa de `LoadCredential`.
3. Qual é a firewall ativa (`ufw`, `nftables`, `firewalld` ou `iptables`) e se há uma firewall da Hetzner Cloud associada ao servidor.
4. O IP público do servidor (IPv4 e IPv6, se houver).

## Passo 2: instalar o binário e o token

```bash
install -m 755 /root/controller-relay /usr/local/bin/controller-relay
/usr/local/bin/controller-relay --version

install -d -m 700 /etc/controller-relay
head -c 32 /dev/urandom | base64 | tr -d '=+/\n' > /etc/controller-relay/token
chmod 600 /etc/controller-relay/token
```

O token é um segredo. Não o escrevas na conversa nem em logs; diz-me só onde ficou, que eu vou buscá-lo.

## Passo 3: criar o serviço

Cria `/etc/systemd/system/controller-relay.service` com este conteúdo, trocando `<IP-PUBLICO>` pelo IPv4 público do servidor:

```ini
[Unit]
Description=controller-relay: emparelha ligacoes cifradas do controller
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/controller-relay --listen :443 --token-file %d/token --tls selfsigned --names <IP-PUBLICO>
LoadCredential=token:/etc/controller-relay/token
StateDirectory=controller-relay
DynamicUser=yes
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
Restart=always
RestartSec=3

[Install]
WantedBy=multi-user.target
```

Depois:

```bash
systemctl daemon-reload
systemctl enable --now controller-relay
systemctl status controller-relay --no-pager
journalctl -u controller-relay -n 20 --no-pager
```

O log tem de mostrar duas linhas: uma com `--relay-pin <64 caracteres hexadecimais>` e outra com `a escutar em [::]:443 (tls=selfsigned)`. Guarda o valor do pin: preciso dele. O certificado fica em `/var/lib/controller-relay` e o pin mantém-se entre reinícios.

## Passo 4: abrir a porta

| Sentido | Protocolo | Porta | Origem | Destino |
|---|---|---|---|---|
| Entrada | TCP | **443** | qualquer endereço (`0.0.0.0/0` e `::/0`) | este servidor |

- Só TCP. Não é preciso UDP nem a porta 80.
- A origem tem de ser "qualquer": os clientes ligam de redes que mudam (hotéis, hotspot de telemóvel, rede de empresa) e não têm IP fixo. A rede de empresa só deixa sair tráfego para a porta 443, por isso a porta não pode ser outra.
- A regra tem de existir nas duas camadas, se ambas estiverem em uso: a **firewall da Hetzner Cloud** (painel ou `hcloud firewall`) e a **firewall do sistema**. Verifica também o IPv6, se o servidor tiver endereço IPv6 público.
- De saída não é preciso nada para este modo de certificado.

## O que não mexer

- Não alteres as regras da VPN nem do SSH. O SSH deve continuar acessível só por VPN.
- Não abras mais nenhuma porta.
- Não mudes o modo de TLS nem instales um proxy à frente sem falares comigo.

## Passo 5: verificar

No próprio servidor:

```bash
curl -sk https://127.0.0.1/healthz        # deve responder: ok
```

De uma máquina **fora da VPN**:

```bash
curl -sk https://<IP-PUBLICO>/healthz     # deve responder: ok
```

Um pedido sem token a qualquer outro caminho deve ser recusado:

```bash
curl -sk -o /dev/null -w '%{http_code}\n' https://<IP-PUBLICO>/v1/room/teste?role=dial   # 401
```

## O que quero de volta

- O IP público (IPv4 e IPv6, se houver) que os clientes devem usar.
- O valor do `--relay-pin` que apareceu no log.
- O caminho do ficheiro do token (não o conteúdo).
- Que firewall(s) alteraste e a regra exata que acrescentaste em cada uma.
- O resultado das três verificações do passo 5.
- Como reverter tudo: parar e desativar o serviço, apagar o binário, `/etc/controller-relay`, a unidade systemd e `/var/lib/controller-relay`, e remover a regra da porta.
