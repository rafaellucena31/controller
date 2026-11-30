# Prompt: mudar o controller-relay para certificado Let's Encrypt (modo acme)

Copia o texto abaixo para quem administra o servidor Linux (65.109.27.206). É uma alteração pequena: uma linha e um reinício. Não é preciso abrir portas nem mexer na firewall.

---

O serviço `controller-relay` já está a correr neste servidor com um certificado autoassinado. Preciso que o mudes para obter um certificado Let's Encrypt real, usando o nome `65-109-27-206.sslip.io` (o sslip.io resolve esse nome para o IP do servidor automaticamente, não é preciso configurar DNS).

## Passo 1: editar a unidade

Em `/etc/systemd/system/controller-relay.service`, troca **só a linha `ExecStart`** por esta:

```ini
ExecStart=/usr/local/bin/controller-relay --listen :443 --token-file %d/token --tls acme --acme-host 65-109-27-206.sslip.io
```

(Ou seja: `--tls selfsigned --names <ip>` passa a `--tls acme --acme-host 65-109-27-206.sslip.io`.) Não mexas em mais nada.

## Passo 2: reiniciar e acompanhar

```bash
systemctl daemon-reload
systemctl restart controller-relay
journalctl -u controller-relay -f --no-pager
```

Ao primeiro pedido HTTPS o relay vai buscar o certificado à Let's Encrypt pela própria porta 443 (desafio TLS-ALPN-01). Pode demorar alguns segundos. O certificado fica guardado em `/var/lib/controller-relay/acme`.

## Passo 3: verificar

```bash
# Agora o certificado é válido e reconhecido (sem -k):
curl -s https://65-109-27-206.sslip.io/healthz          # deve responder: ok
```

Se der erro de certificado, espera 10-20 s (a emissão pode ainda estar a decorrer) e repete. Se ao fim de 1 minuto continuar a falhar, manda-me as últimas 30 linhas de `journalctl -u controller-relay --no-pager`.

## O que quero de volta

- O resultado do `curl` do passo 3.
- Confirmação de que o serviço ficou `active (running)` (`systemctl status controller-relay --no-pager`).

## Como reverter

Repor a linha `ExecStart` anterior (`--tls selfsigned --names 65.109.27.206`), `systemctl daemon-reload` e `systemctl restart controller-relay`.
