// node sealedrelay.test.mjs
import assert from 'node:assert/strict';
import { createDecipheriv, createPrivateKey, createPublicKey, diffieHellman, hkdfSync } from 'node:crypto';
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { deliverSealedRelay, readSealedPub, sealRelay, sealedRelayFile, sealedRelayReady, validSealedPub } from './src/main/sealedrelay.ts';

// A chave de teste do servidor (internal/sealed/relaybox_test.go): 01..20.
const PRIV = Buffer.from(Array.from({ length: 32 }, (_, i) => i + 1)).toString('base64url');
const PUB = 'B6N8vBQgk8i3VdwbEOhstCY3StFqqFPtC9_AsrhtHHw';
const INFO = 'controller-server/relay/v1';

/** O que o servidor faz para abrir (internal/sealed.Config.OpenRelay). */
function open(box) {
  const b = Buffer.from(box.trim(), 'base64url');
  const eph = b.subarray(0, 32);
  const privateKey = createPrivateKey({ key: { kty: 'OKP', crv: 'X25519', x: PUB, d: PRIV }, format: 'jwk' });
  const publicKey = createPublicKey({ key: { kty: 'OKP', crv: 'X25519', x: eph.toString('base64url') }, format: 'jwk' });
  const shared = diffieHellman({ privateKey, publicKey });
  const key = Buffer.from(hkdfSync('sha256', shared, Buffer.concat([eph, Buffer.from(PUB, 'base64url')]), INFO, 32));
  const d = createDecipheriv('aes-256-gcm', key, b.subarray(32, 44));
  d.setAAD(Buffer.from(INFO));
  d.setAuthTag(b.subarray(b.length - 16));
  return Buffer.concat([d.update(b.subarray(44, b.length - 16)), d.final()]).toString('utf8');
}

function temp(t) {
  const dir = mkdtempSync(join(tmpdir(), 'compilot-sealed-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

const json = JSON.stringify({ url: 'wss://novo.exemplo:8443', room: 'sala-nova', token: 'token-novo-0123456789' });

test('o servidor abre o que o COMPILOT cifra, e mais ninguém o lê', () => {
  const box = sealRelay(PUB, json);
  assert.match(box, /^[A-Za-z0-9_-]+$/);
  assert.equal(open(box), json);
  assert.notEqual(sealRelay(PUB, json), box, 'duas cifras iguais');
  const raw = Buffer.from(box, 'base64url').toString('latin1');
  for (const v of ['novo.exemplo', 'sala-nova', 'token-novo-0123456789']) {
    assert.ok(!box.includes(v) && !raw.includes(v), `${v} lê-se no ficheiro`);
  }
  // Alterado, não abre.
  const bad = Buffer.from(box, 'base64url');
  bad[50] ^= 1;
  assert.throws(() => open(bad.toString('base64url')));
  assert.equal(open(sealRelay(PUB, 'acentuação: é ç ã')), 'acentuação: é ç ã');
});

test('só aceita uma chave pública com o formato do servidor', () => {
  assert.ok(validSealedPub(PUB));
  for (const bad of ['', 'curta', PUB + 'A', PUB.slice(0, 42) + '=', PUB.slice(0, 42) + '+']) {
    assert.ok(!validSealedPub(bad), bad);
    assert.throws(() => sealRelay(bad, json), /chave pública inválida/);
  }
});

test('lê a chave pública que o servidor selado deixa na pasta', (t) => {
  const dir = temp(t);
  assert.equal(readSealedPub(dir), '', 'sem ficheiro o servidor não é selado');
  writeFileSync(join(dir, 'relay.pub'), '');
  assert.equal(readSealedPub(dir), '', 'vazio: o servidor ainda não arrancou');
  writeFileSync(join(dir, 'relay.pub'), 'isto não é uma chave\n');
  assert.equal(readSealedPub(dir), '');
  writeFileSync(join(dir, 'relay.pub'), PUB + '\r\n');
  assert.equal(readSealedPub(dir), PUB);
});

test('entrega o relay cifrado e retira-o', (t) => {
  const dir = temp(t);
  const file = sealedRelayFile(dir);
  assert.ok(!sealedRelayReady(dir));
  // Sem a pasta que o instalador cria, não inventa uma (ficava aberta a todos).
  assert.throws(() => deliverSealedRelay(dir, PUB, json), /install-server\.ps1/);
  assert.ok(!existsSync(join(dir, 'relay')));

  mkdirSync(join(dir, 'relay'));
  assert.ok(sealedRelayReady(dir));
  deliverSealedRelay(dir, PUB, json);
  const first = readFileSync(file, 'utf8');
  assert.equal(open(first), json);
  assert.ok(!first.includes('novo.exemplo'));
  assert.deepEqual(readdirSync(join(dir, 'relay')), ['relay.sealed'], 'ficou um ficheiro temporário');

  // Outra entrega substitui a anterior.
  const other = JSON.stringify({ url: 'wss://outro.exemplo', room: 'x', token: 'outro-token' });
  deliverSealedRelay(dir, PUB, other);
  assert.equal(open(readFileSync(file, 'utf8')), other);

  // Desligado: o ficheiro sai; e não é erro já não estar lá (o servidor apaga-o
  // quando o relay é o do executável).
  deliverSealedRelay(dir, PUB, null);
  assert.ok(!existsSync(file));
  deliverSealedRelay(dir, PUB, null);
  assert.ok(existsSync(join(dir, 'relay')));
});
