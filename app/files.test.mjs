import assert from 'node:assert/strict';
import { test } from 'node:test';
import fs, { mkdtemp, mkdir, open, readdir, writeFile, readFile, rm, unlink } from 'node:fs/promises';
import { syncBuiltinESMExports } from 'node:module';
import { EventEmitter } from 'node:events';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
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

async function saveFixture(t) {
  const dir = await temp(t);
  const path = join(dir, 'a');
  await writeFile(path, 'original comprido');
  const data = { ...await openText(path), text: 'curto' };
  const handle = await open(path);
  await handle.close();
  return { dir, path, data, proto: Object.getPrototypeOf(handle) };
}

test('uma falha a meio da escrita deixa só o original intacto', async t => {
  const { dir, path, data, proto } = await saveFixture(t);
  t.mock.method(proto, 'writeFile', async function (bytes) {
    await this.write(bytes.subarray(0, 2));
    throw new Error('sem espaço');
  });
  await assert.rejects(saveText(path, data), /sem espaço/);
  assert.equal(await readFile(path, 'utf8'), 'original comprido');
  assert.deepEqual(await readdir(dir), ['a']);
});

test('conflito no fim da gravação conserva a edição externa e remove o temporário', async t => {
  const { dir, path, data, proto } = await saveFixture(t);
  const sync = proto.sync;
  t.mock.method(proto, 'sync', async function () {
    await sync.call(this);
    await writeFile(path, 'edição externa');
  });
  const result = await saveText(path, data);
  assert.equal(await readFile(path, 'utf8'), 'edição externa');
  assert.deepEqual(result, { conflict: true, version: (await openText(path)).version });
  assert.deepEqual(await readdir(dir), ['a']);
});

test('gravações concorrentes respeitam a versão e encurtam sem deixar restos', async t => {
  const { dir, path, data } = await saveFixture(t);
  if (process.platform !== 'win32') await fs.chmod(path, 0o750);
  const [first, second] = await Promise.all([saveText(path, data), saveText(path, { ...data, text: 'outra' })]);
  assert.equal(first.conflict, false);
  assert.deepEqual(second, { conflict: true, version: first.version });
  assert.equal(await readFile(path, 'utf8'), 'curto');
  if (process.platform !== 'win32') assert.equal((await fs.stat(path)).mode & 0o777, 0o750);
  assert.deepEqual(await readdir(dir), ['a']);
});

test('Windows repete falhas transitórias do rename e revalida o destino', { skip: process.platform !== 'win32' }, async t => {
  const { dir, path, data } = await saveFixture(t);
  const rename = fs.rename;
  const errors = ['EPERM', 'EBUSY', 'EACCES'];
  const mock = t.mock.method(fs, 'rename', async (tmp, dest) => {
    const code = errors.shift();
    if (code) throw Object.assign(Error(code), { code });
    return rename(tmp, dest);
  });
  syncBuiltinESMExports();
  try {
    const saved = await saveText(path, data);
    assert.equal(saved.conflict, false);
    assert.equal(mock.mock.callCount(), 4);
    mock.mock.mockImplementationOnce(async () => {
      await writeFile(path, 'externo');
      throw Object.assign(Error('ocupado'), { code: 'EBUSY' });
    });
    assert.ok((await saveText(path, { ...data, version: saved.version })).conflict);
    assert.equal(await readFile(path, 'utf8'), 'externo');
    assert.deepEqual(await readdir(dir), ['a']);
  } finally {
    mock.mock.restore();
    syncBuiltinESMExports();
  }
});

test('packed-refs distingue Feature de feature e aceita hashes em maiúsculas', async t => {
  const root = await temp(t);
  const git = join(root, '.git');
  await mkdir(git);
  await writeFile(join(git, 'packed-refs'), 'a'.repeat(40) + ' refs/heads/Feature\n' + 'B'.repeat(40) + ' refs/heads/feature\n');
  for (const [branch, commit] of [['Feature', 'aaaaaaa'], ['feature', 'bbbbbbb']]) {
    await writeFile(join(git, 'HEAD'), 'ref: refs/heads/' + branch + '\n');
    assert.equal((await repository(join(root, 'a'))).commit, commit);
  }
});

test('Voltar ao editor conserva bandeja e agent até a saída ser confirmada', async () => {
  const app = Object.assign(new EventEmitter(), { requestSingleInstanceLock: () => true, whenReady: () => new Promise(() => {}) });
  const webContents = new EventEmitter();
  let answer = 0;
  const stopped = [];
  const modules = {
    electron: { app, protocol: { registerSchemesAsPrivileged() {} }, dialog: { showMessageBoxSync: () => answer } },
    './pinned': { stopPinned: () => stopped.push('pinned') },
    './browser': { stopBrowser: () => stopped.push('browser') },
  };
  async function load(name, setup = '') {
    const source = await readFile(new URL('./src/main/' + name + '.ts', import.meta.url), 'utf8');
    const { outputText } = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } });
    const exports = {};
    runInNewContext(outputText + setup, { exports, process, stopped, require: id => modules[id] ?? {} });
    return exports;
  }
  const { confirmFileClose } = await load('files-ipc');
  let visible = false;
  let stayed = 0;
  confirmFileClose({ webContents, isVisible: () => visible, show: () => { visible = true; } }, () => stayed++);
  await load('main', `tray = { destroy: () => stopped.push('tray') }; child = { kill: () => stopped.push('agent') };`);
  function quit() {
    app.emit('before-quit');
    let discard = false;
    webContents.emit('will-prevent-unload', { preventDefault() { discard = true; } });
    if (discard) app.emit('will-quit');
  }
  quit();
  assert.deepEqual(stopped, []);
  assert.ok(visible, 'da bandeja, a pergunta mostra primeiro a janela');
  assert.equal(stayed, 1, 'ficou: a app já não está a sair');
  answer = 1;
  quit();
  assert.equal(stayed, 1);
  assert.deepEqual(stopped.sort(), ['agent', 'browser', 'pinned', 'tray']);
});

test('nome da app nas notificações do Windows', async () => {
  const source = await readFile(new URL('./src/main/pinned.ts', import.meta.url), 'utf8');
  const { outputText } = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 } });
  const exports = {};
  runInNewContext(outputText, { exports, process, require: () => ({}) });
  const [name, image] = exports.identityArgs('COMPILOT.Desktop.22355', 'COMPILOT «casa»', 'C:\\a b\\x.png');
  assert.equal(name[1], 'HKCU\\Software\\Classes\\AppUserModelId\\COMPILOT.Desktop.22355');
  assert.deepEqual([...name.slice(2)], ['/v', 'DisplayName', '/t', 'REG_SZ', '/d', 'COMPILOT «casa»', '/f']);
  assert.deepEqual([...image.slice(2)], ['/v', 'IconUri', '/t', 'REG_SZ', '/d', 'C:\\a b\\x.png', '/f']);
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
