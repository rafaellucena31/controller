import assert from 'node:assert/strict';
import { test } from 'node:test';
import { mkdtemp, mkdir, writeFile, readFile, rm, unlink } from 'node:fs/promises';
import { hostname, tmpdir } from 'node:os';
import { join, relative, sep } from 'node:path';
import { FileAccess, decodeFile, encodeFile, fileInfo, openText, repository, saveText } from './src/main/files.ts';
import { fileLanguage } from './src/renderer/fileLanguage.ts';

async function temp(t) {
  const dir = await mkdtemp(join(tmpdir(), 'compilot-files-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  return dir;
}

test('linguagem pelo nome, extensão e texto simples', () => {
  for (const [file, name] of Object.entries({
    'c:\\dir\\index.TSX': 'TSX', 'foo.d.ts': 'TypeScript', 'a.jsx': 'JSX', 'b.js': 'JavaScript',
    Dockerfile: 'Dockerfile', 'Dockerfile.dev': 'Dockerfile', 'x.sh': 'Shell', 'x.ps1': 'PowerShell',
    'x.cs': 'C#', 'x.go': 'Go', 'x.rs': 'Rust', 'x.md': 'Markdown', 'x.py': 'Python',
    'x.yaml': 'YAML', 'x.toml': 'TOML', 'x.properties': 'INI', 'x.cpp': 'C/C++',
    'x.sql': 'SQL', 'x.xml': 'XML', 'x.html': 'HTML', 'x.css': 'CSS', 'x.json': 'JSON',
    'x.java': 'Java', 'x.php': 'PHP', 'x.out': 'Texto simples', '/a.js/README': 'Texto simples',
  })) assert.equal(fileLanguage(file).name, name);
});

test('UTF-8, BOM, finais de linha, bytes nulos e sequências inválidas', () => {
  for (const bom of ['', '\ufeff']) for (const eol of ['\n', '\r\n']) {
    const bytes = Buffer.from(bom + 'ação' + eol + 'fim' + eol);
    const data = decodeFile(bytes);
    assert.equal(data.text, 'ação\nfim\n');
    assert.equal(data.bom, !!bom);
    assert.equal(data.eol, eol);
    assert.deepEqual(encodeFile(data), bytes);
  }
  const mixed = decodeFile(Buffer.from('um\r\ndois\ntrês\r\n'));
  assert.equal(encodeFile({ ...mixed, text: '1\n2\n3\n' }).toString(), '1\r\n2\n3\r\n');
  assert.equal(decodeFile(Buffer.from('a\0b')), null);
  assert.equal(decodeFile(Buffer.from([0xc3, 0x28])), null);
  assert.equal(decodeFile(Buffer.alloc(0)).text, '');
});

test('ficheiros ausentes, binários e acima do limite não abrem', async t => {
  const path = join(await temp(t), 'a');
  assert.equal((await fileInfo(path)).kind, 'missing');
  await writeFile(path, Buffer.from([0, 5]));
  assert.equal((await fileInfo(path)).kind, 'binary');
  assert.equal((await fileInfo(path)).size, 2);
  await assert.rejects(openText(path));
  await writeFile(path, Buffer.alloc(2 * 1024 * 1024 + 1, 65));
  assert.equal((await fileInfo(path)).kind, 'large');
  await assert.rejects(openText(path));
});

test('o hash deteta até alterações do mesmo tamanho e volta a conferir a confirmação', async t => {
  const path = join(await temp(t), 'a');
  await writeFile(path, '\ufeffabc\r\n');
  const data = await openText(path);
  data.text = 'z\n';
  await writeFile(path, '\ufeffdef\r\n');
  const first = await saveText(path, data);
  assert.ok(first.conflict);
  assert.equal(await readFile(path, 'utf8'), '\ufeffdef\r\n');
  await writeFile(path, 'mais recente');
  const second = await saveText(path, { ...data, version: first.version });
  assert.ok(second.conflict);
  const saved = await saveText(path, { ...data, version: second.version });
  assert.ok(!saved.conflict);
  assert.equal(await readFile(path, 'utf8'), '\ufeffz\r\n');
  assert.equal((await openText(path)).version, saved.version);
  await unlink(path);
  assert.deepEqual(await saveText(path, data), { conflict: true, version: 'missing' });
  assert.ok(!(await saveText(path, { ...data, version: 'missing' })).conflict);
});

test('repositório, worktree com gitdir relativo, submódulo e HEAD destacado', async t => {
  const root = await temp(t);
  const git = join(root, '.git');
  const head = join(git, 'HEAD');
  const path = join(root, 'repo', 'sub', 'ficheiro.txt');
  await mkdir(git);
  await mkdir(join(root, 'repo', 'sub'), { recursive: true });
  await writeFile(head, 'ref: refs/heads/teste/ramo\n');
  assert.equal((await repository(path)).branch, 'teste/ramo');
  const pointer = join(root, 'repo', '.git');
  await writeFile(pointer, 'gitdir: ' + relative(join(root, 'repo'), git) + '\n');
  // Ramo ainda sem commits: sem commit.
  assert.deepEqual(await repository(path), { name: 'repo', branch: 'teste/ramo', commit: '' });
  // O commit do ramo, solto em refs/heads…
  await mkdir(join(git, 'refs', 'heads', 'teste'), { recursive: true });
  await writeFile(join(git, 'refs', 'heads', 'teste', 'ramo'), '1234567890'.repeat(4) + '\n');
  assert.deepEqual(await repository(path), { name: 'repo', branch: 'teste/ramo', commit: '1234567' });
  // …ou só em packed-refs, depois de um gc.
  await unlink(join(git, 'refs', 'heads', 'teste', 'ramo'));
  await writeFile(join(git, 'packed-refs'), '# pack-refs with: peeled fully-peeled sorted\n' + 'ffffffffff'.repeat(4) + ' refs/heads/teste/ramo2\n' + 'ABCDEF0123'.repeat(4) + ' refs/heads/teste/ramo\n');
  assert.deepEqual(await repository(path), { name: 'repo', branch: 'teste/ramo', commit: 'abcdef0' });
  // Numa worktree, os ramos estão na pasta comum.
  const wt = join(git, 'worktrees', 'w');
  await mkdir(wt, { recursive: true });
  await writeFile(join(wt, 'HEAD'), 'ref: refs/heads/teste/ramo\n');
  await writeFile(join(wt, 'commondir'), '../..\n');
  await writeFile(pointer, 'gitdir: ' + wt);
  assert.deepEqual(await repository(path), { name: 'repo', branch: 'teste/ramo', commit: 'abcdef0' });
  // HEAD destacado: só o commit.
  await writeFile(pointer, 'gitdir: ' + git);
  await writeFile(head, 'abcdef1234'.repeat(4));
  assert.deepEqual(await repository(path), { name: 'repo', branch: '', commit: 'abcdef1' });
  await writeFile(head, 'inválido');
  assert.equal(await repository(path), undefined);
});

test('só os caminhos do hub para esta conversa e máquina, normalizados', async t => {
  const dir = await temp(t);
  const path = join(dir, 'a');
  const access = new FileAccess();
  const file = { path, machine: 'compilot', host: hostname(), instance: 'instancia' };
  assert.throws(() => access.path('s', path));
  access.register('s', [file], 'instancia');
  assert.equal(access.path('s', dir + sep + '.' + sep + 'a'), path);
  assert.throws(() => access.path('s', join(dir, '..', 'a')));
  assert.throws(() => access.path('outra', path));
  for (const other of [{ host: 'outro-' + hostname() }, { instance: 'outra' }, { host: '' }]) {
    access.register('s', [{ ...file, ...other, local: true }], 'instancia');
    assert.throws(() => access.path('s', path));
  }
  access.register('s', [{ ...file, machine: 'hub' }], 'instancia');
  assert.equal(access.path('s', path), path);
  access.register('s', [], 'instancia');
  assert.throws(() => access.path('s', path));
});
