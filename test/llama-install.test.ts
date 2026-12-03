import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { chmod, copyFile, mkdir, mkdtemp, readFile, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';

const exec = promisify(execFile);

async function fixture() {
  const home = await mkdtemp(join(tmpdir(), 'turnpost-llama-install-'));
  const bin = join(home, 'bin');
  const log = join(home, 'systemctl.log');
  await mkdir(bin);
  await writeFile(join(bin, 'systemctl'), '#!/bin/sh\nprintf "%s\\n" "$*" >> "$SYSTEMCTL_LOG"\n', { mode: 0o755 });
  await writeFile(log, '');
  return {
    home, log,
    env: { ...process.env, HOME: home, XDG_CONFIG_HOME: join(home, '.config'), PATH: [bin, process.env.PATH].join(delimiter), SYSTEMCTL_LOG: log },
  };
}

test('embedding service installation rejects an unverified release', async t => {
  const f = await fixture();
  t.after(() => rm(f.home, { recursive: true, force: true }));
  const archive = join(f.home, 'invalid.tar.gz');
  await writeFile(archive, 'not a release');
  await assert.rejects(exec('sh', ['deploy/install-llama-service.sh'], {
    env: { ...f.env, LLAMA_ARCHIVE_FILE: archive },
  }), /SHA-256/);
  const log = await readFile(f.log, 'utf8');
  assert.doesNotMatch(log, /restart|enable/);
});

test('embedding service installation rejects a blank existing API key', async t => {
  const archive = process.env.TURNPOST_TEST_LLAMA_ARCHIVE;
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!archive || !model) {
    t.skip('set TURNPOST_TEST_LLAMA_ARCHIVE and TURNPOST_TEST_GGUF_MODEL to run');
    return;
  }
  const f = await fixture();
  t.after(() => rm(f.home, { recursive: true, force: true }));
  const config = join(f.home, '.config/llama-embeddings');
  await mkdir(config, { recursive: true });
  const keyPath = join(config, 'api-key');
  await writeFile(keyPath, '\n', { mode: 0o600 });
  await assert.rejects(exec('sh', ['deploy/install-llama-service.sh'], {
    env: { ...f.env, LLAMA_ARCHIVE_FILE: archive, LLAMA_MODEL_SOURCE: model },
  }), /API key/i);
  assert.equal(await readFile(keyPath, 'utf8'), '\n');
  assert.doesNotMatch(await readFile(f.log, 'utf8'), /restart|enable/);
});

test('embedding service installation rejects an incomplete existing release', async t => {
  const archive = process.env.TURNPOST_TEST_LLAMA_ARCHIVE;
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  const server = process.env.TURNPOST_TEST_LLAMA_SERVER;
  if (!archive || !model || !server) {
    t.skip('set TURNPOST_TEST_LLAMA_ARCHIVE, TURNPOST_TEST_GGUF_MODEL, and TURNPOST_TEST_LLAMA_SERVER to run');
    return;
  }
  const f = await fixture();
  t.after(() => rm(f.home, { recursive: true, force: true }));
  const release = join(f.home, '.local/share/llama-embeddings/release.b8100');
  await mkdir(release, { recursive: true });
  await copyFile(server, join(release, 'llama-server'));
  await chmod(join(release, 'llama-server'), 0o755);
  await assert.rejects(exec('sh', ['deploy/install-llama-service.sh'], {
    env: { ...f.env, LLAMA_ARCHIVE_FILE: archive, LLAMA_MODEL_SOURCE: model },
  }), /release differs from the verified archive/i);
  assert.doesNotMatch(await readFile(f.log, 'utf8'), /restart|enable/);
});

test('embedding service installation preserves its private API key', async t => {
  const archive = process.env.TURNPOST_TEST_LLAMA_ARCHIVE;
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!archive || !model) {
    t.skip('set TURNPOST_TEST_LLAMA_ARCHIVE and TURNPOST_TEST_GGUF_MODEL to run');
    return;
  }
  const f = await fixture();
  t.after(() => rm(f.home, { recursive: true, force: true }));
  const env = { ...f.env, LLAMA_ARCHIVE_FILE: archive, LLAMA_MODEL_SOURCE: model };
  await exec('sh', ['deploy/install-llama-service.sh'], { env });
  const keyPath = join(f.home, '.config/llama-embeddings/api-key');
  const key = await readFile(keyPath, 'utf8');
  assert.ok(key.trim().length >= 32);
  assert.equal((await stat(keyPath)).mode & 0o077, 0);
  const unit = await readFile(join(f.home, '.config/systemd/user/llama-embeddings.service'), 'utf8');
  assert.match(unit, /llama-embeddings\/start/);
  assert.match(await readFile(f.log, 'utf8'), /enable.*llama-embeddings\.service/);
  assert.match(await readFile(f.log, 'utf8'), /restart.*llama-embeddings\.service/);
  assert.ok((await stat(join(f.home, '.local/share/llama-embeddings/llama-b8100.tar.gz'))).size > 0);
  await writeFile(join(f.home, 'bin/curl'), '#!/bin/sh\nexit 1\n', { mode: 0o755 });
  await exec('sh', ['deploy/install-llama-service.sh'], { env: { ...f.env, LLAMA_ARCHIVE_FILE: '', LLAMA_MODEL_SOURCE: model } });
  assert.equal(await readFile(keyPath, 'utf8'), key);
});
