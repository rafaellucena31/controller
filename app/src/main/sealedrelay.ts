// O relay de um controller-server selado muda por um ficheiro cifrado para a
// chave pública do executável: só ele o abre, e quem escreve (este COMPILOT)
// não o consegue ler de volta. O outro lado, e o formato, estão em
// internal/sealed/relaybox.go.
import { createCipheriv, createPublicKey, diffieHellman, generateKeyPairSync, hkdfSync, randomBytes } from 'node:crypto';
import { existsSync, readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const INFO = 'controller-server/relay/v1';

/** Uma chave pública X25519 em base64 (URL, sem '='), como o servidor a escreve em relay.pub. */
export function validSealedPub(pub: string): boolean {
  return /^[A-Za-z0-9_-]{43}$/.test(pub);
}

/** Cifra plain para o executável com a chave pública pub. Cada chamada dá um resultado diferente. */
export function sealRelay(pub: string, plain: string): string {
  if (!validSealedPub(pub)) throw new Error('chave pública inválida');
  const to = createPublicKey({ key: { kty: 'OKP', crv: 'X25519', x: pub }, format: 'jwk' });
  const eph = generateKeyPairSync('x25519');
  const ephRaw = Buffer.from(eph.publicKey.export({ format: 'jwk' }).x as string, 'base64url');
  const toRaw = Buffer.from(pub, 'base64url');
  const shared = diffieHellman({ privateKey: eph.privateKey, publicKey: to });
  const key = Buffer.from(hkdfSync('sha256', shared, Buffer.concat([ephRaw, toRaw]), INFO, 32));
  const nonce = randomBytes(12);
  const cipher = createCipheriv('aes-256-gcm', key, nonce);
  cipher.setAAD(Buffer.from(INFO));
  const body = Buffer.concat([cipher.update(plain, 'utf8'), cipher.final()]);
  return Buffer.concat([ephRaw, nonce, body, cipher.getAuthTag()]).toString('base64url');
}

// Onde o servidor selado e o COMPILOT se encontram, dentro da pasta do
// controller (cmd/controller-server/sealed.go): o servidor escreve a chave
// pública em relay.pub, o COMPILOT entrega o relay em relay/relay.sealed.
export function sealedRelayFile(dir: string): string {
  return join(dir, 'relay', 'relay.sealed');
}

/** A chave pública do servidor selado desta máquina; '' se o servidor não é selado. */
export function readSealedPub(dir: string): string {
  try {
    const pub = readFileSync(join(dir, 'relay.pub'), 'utf8').trim();
    return validSealedPub(pub) ? pub : '';
  } catch {
    return '';
  }
}

/** Há onde entregar o relay? A pasta é o instalador (ou o servidor) que a cria. */
export function sealedRelayReady(dir: string): boolean {
  return existsSync(join(dir, 'relay'));
}

/**
 * Entrega ao servidor selado o relay em json, cifrado, ou (com null) retira o
 * que lá estava, para ele voltar ao relay do executável. O servidor apaga o
 * ficheiro sozinho quando o relay entregue é igual ao do executável.
 */
export function deliverSealedRelay(dir: string, pub: string, json: string | null): void {
  const file = sealedRelayFile(dir);
  try {
    if (json === null) {
      try {
        unlinkSync(file);
      } catch (err) {
        if ((err as NodeJS.ErrnoException).code !== 'ENOENT') throw err;
      }
      return;
    }
    // Aparece inteiro, de uma vez: o servidor nunca o lê a meio.
    const tmp = file + '.tmp';
    writeFileSync(tmp, sealRelay(pub, json) + '\n', { mode: 0o600 });
    renameSync(tmp, file);
  } catch (err) {
    const code = (err as NodeJS.ErrnoException).code;
    if (code === 'ENOENT') {
      throw new Error(`Não encontro a pasta de ${file}: o controller-server selado desta máquina tem de ser instalado com o install-server.ps1 atual.`);
    }
    throw new Error(`Não consigo escrever em ${file} (${code ?? err}): o controller-server foi instalado para outra conta? Reinstala-o com -RelayUser.`);
  }
}
