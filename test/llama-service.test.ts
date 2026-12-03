import assert from 'node:assert/strict';
import { execFile, spawn } from 'node:child_process';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { createServer } from 'node:net';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js';
import { startTurnpost } from './support/server.ts';

const exec = promisify(execFile);

test('the standalone service refuses invalid API keys', async t => {
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!model) {
    t.skip('set TURNPOST_TEST_GGUF_MODEL to run');
    return;
  }
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-llama-key-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const keyFile = join(dir, 'api-key');
  const server = join(dir, 'llama-server');
  await writeFile(server, '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  for (const invalid of ['\n', '   \n', 'first\nsecond\n', 'a\0b\n']) {
    await writeFile(keyFile, invalid, { mode: 0o600 });
    await assert.rejects(exec('sh', ['deploy/llama-service-start.sh'], { env: {
      ...process.env, HOME: dir, XDG_CONFIG_HOME: join(dir, '.config'), PATH: [dir, process.env.PATH].join(delimiter),
      LLAMA_SERVER_BIN: server, LLAMA_MODEL_PATH: model, LLAMA_API_KEY_FILE: keyFile,
    } }), /API key/i);
  }
});

test('the default standalone service needs neither Docker nor iproute2 and ignores inherited llama.cpp settings', async t => {
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!model) {
    t.skip('set TURNPOST_TEST_GGUF_MODEL to run');
    return;
  }
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-llama-env-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const keyFile = join(dir, 'api-key');
  const server = join(dir, 'llama-server');
  await writeFile(keyFile, 'test-key\n', { mode: 0o600 });
  await writeFile(server, '#!/bin/sh\n[ -z "${LLAMA_API_KEY+x}${LLAMA_ARG_DOCKER_REPO+x}${LLAMA_ARG_ROPE_FREQ_BASE+x}" ]\n', { mode: 0o755 });
  for (const tool of ['docker', 'ip']) {
    await writeFile(join(dir, tool), '#!/bin/sh\nexit 1\n', { mode: 0o755 });
  }
  await exec('sh', ['deploy/llama-service-start.sh'], { env: {
    ...process.env, HOME: dir, XDG_CONFIG_HOME: join(dir, '.config'), PATH: [dir, process.env.PATH].join(delimiter),
    LLAMA_SERVER_BIN: server, LLAMA_MODEL_PATH: model, LLAMA_API_KEY_FILE: keyFile,
    LLAMA_BIND: undefined, LLAMA_PORT: undefined,
    LLAMA_API_KEY: 'ambient-key', LLAMA_ARG_DOCKER_REPO: 'ambient/model', LLAMA_ARG_ROPE_FREQ_BASE: '1',
  } });
  assert.equal((await readFile(join(dir, '.config/llama-embeddings/endpoint'), 'utf8')).trim(), 'http://127.0.0.1:8081');
});

test('the opt-in Docker bridge listener requires access to a gateway on the host', async t => {
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!model) {
    t.skip('set TURNPOST_TEST_GGUF_MODEL to run');
    return;
  }
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-llama-gateway-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const keyFile = join(dir, 'api-key');
  const server = join(dir, 'llama-server');
  await writeFile(keyFile, 'test-key\n', { mode: 0o600 });
  await writeFile(server, '#!/bin/sh\nexit 0\n', { mode: 0o755 });
  const docker = join(dir, 'docker');
  const ip = join(dir, 'ip');
  const env = {
    ...process.env, HOME: dir, XDG_CONFIG_HOME: join(dir, '.config'), PATH: [dir, process.env.PATH].join(delimiter),
    LLAMA_SERVER_BIN: server, LLAMA_MODEL_PATH: model, LLAMA_API_KEY_FILE: keyFile,
    LLAMA_BIND: 'docker-bridge', LLAMA_PORT: '8082',
  };
  const start = (settings = env) => exec('sh', ['deploy/llama-service-start.sh'], { env: settings });
  await assert.rejects(start({ ...env, LLAMA_BIND: '0.0.0.0' }), /LLAMA_BIND must be loopback or docker-bridge/);

  await writeFile(docker, '#!/bin/sh\necho "Permission denied" >&2\nexit 1\n', { mode: 0o755 });
  await assert.rejects(start(), /permission denied/i);
  await writeFile(docker, '#!/bin/sh\nprintf "192.0.2.10\\n"\n', { mode: 0o755 });
  await writeFile(ip, '#!/bin/sh\nprintf "192.0.2.10 via 192.0.2.1 dev test0\\n"\n', { mode: 0o755 });
  await assert.rejects(start(), /bridge gateway.*host/i);

  await writeFile(ip, '#!/bin/sh\nprintf "local 192.0.2.10 dev lo src 192.0.2.10\\n"\n', { mode: 0o755 });
  await start();
  assert.equal((await readFile(join(dir, '.config/llama-embeddings/endpoint'), 'utf8')).trim(), 'http://192.0.2.10:8082');
});

async function unusedPort(host: string): Promise<number> {
  const socket = createServer();
  await new Promise<void>((resolve, reject) => socket.once('error', reject).listen(0, host, resolve));
  const address = socket.address();
  assert.ok(address && typeof address !== 'string');
  await new Promise<void>((resolve, reject) => socket.close(error => error ? reject(error) : resolve()));
  return address.port;
}

test('the standalone service listens on loopback and protects embedding APIs', async t => {
  const binary = process.env.TURNPOST_TEST_LLAMA_SERVER;
  const model = process.env.TURNPOST_TEST_GGUF_MODEL;
  if (!binary || !model || !process.env.TURNPOST_TEST_BINARY) {
    t.skip('set TURNPOST_TEST_LLAMA_SERVER, TURNPOST_TEST_GGUF_MODEL, and TURNPOST_TEST_BINARY to run');
    return;
  }
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-llama-service-'));
  const host = '127.0.0.1';
  const port = await unusedPort(host);
  const key = 'standalone-service-contract-key';
  const keyFile = join(dir, 'api-key');
  await writeFile(keyFile, `${key}\n`, { mode: 0o600 });

  const child = spawn('sh', ['deploy/llama-service-start.sh'], {
    env: {
      ...process.env,
      HOME: dir,
      XDG_CONFIG_HOME: join(dir, '.config'),
      LLAMA_BIND: undefined,
      LLAMA_SERVER_BIN: binary,
      LLAMA_MODEL_PATH: model,
      LLAMA_API_KEY_FILE: keyFile,
      LLAMA_API_KEY: 'ambient-extra-key',
      LLAMA_PORT: String(port),
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  child.stdout.resume();
  let stderr = '';
  child.stderr.setEncoding('utf8');
  child.stderr.on('data', (chunk: string) => { stderr = (stderr + chunk).slice(-16384); });
  const closed = new Promise<{ code: number | null; signal: NodeJS.Signals | null }>(resolve => {
    child.once('close', (code, signal) => resolve({ code, signal }));
  });
  t.after(async () => {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
    await closed;
    await rm(dir, { recursive: true, force: true });
  });

  const root = `http://${host}:${port}`;
  const deadline = Date.now() + 30_000;
  while (true) {
    if (child.exitCode !== null || child.signalCode !== null) {
      throw new Error(`llama service exited before listening: ${stderr}`);
    }
    try {
      if ((await fetch(`${root}/health`)).ok) break;
    } catch {}
    if (Date.now() >= deadline) throw new Error(`llama service did not start: ${stderr}`);
    await delay(100);
  }

  assert.equal((await readFile(join(dir, '.config/llama-embeddings/endpoint'), 'utf8')).trim(), root);
  const slotResponse = await fetch(`${root}/slots`, { headers: { Authorization: `Bearer ${key}` } });
  assert.equal(slotResponse.status, 200);
  const slots = await slotResponse.json() as { n_ctx: number }[];
  assert.equal(slots.length, 2);
  assert.ok(slots.every(slot => slot.n_ctx >= 8192));

  const body = JSON.stringify({ content: 'Hello café', add_special: true, parse_special: true });
  const unauthorized = await fetch(`${root}/tokenize`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body,
  });
  assert.equal(unauthorized.status, 401);
  await unauthorized.body?.cancel();
  const ambientKey = await fetch(`${root}/tokenize`, {
    method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: 'Bearer ambient-extra-key' }, body,
  });
  assert.equal(ambientKey.status, 401);
  await ambientKey.body?.cancel();
  const tokenized = await fetch(`${root}/tokenize`, {
    method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${key}` }, body,
  });
  assert.equal(tokenized.status, 200);
  const tokens = await tokenized.json() as { tokens: number[] };
  assert.ok(tokens.tokens.length >= 2);

  const embed = async (input: string | string[]) => {
    const response = await fetch(`${root}/v1/embeddings`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${key}` },
      body: JSON.stringify({ model: 'granite-embedding-small-english-r2', input }),
    });
    assert.equal(response.status, 200);
    return await response.json() as { data: { index: number; embedding: number[] }[]; usage: { prompt_tokens: number } };
  };
  const texts = ['Hello café', 'A heliograph observation.'];
  const output = await embed(texts[0]);
  assert.equal(output.usage.prompt_tokens, tokens.tokens.length);
  assert.equal(output.data[0].embedding.length, 384);
  assert.ok(output.data[0].embedding.every(Number.isFinite));
  const norm = Math.hypot(...output.data[0].embedding);
  assert.ok(Math.abs(norm - 1) < 0.00001);

  const expected = [output.data[0].embedding, (await embed(texts[1])).data[0].embedding];
  const concurrent = await Promise.all(texts.map(text => embed(text)));
  const batched = await embed(texts);
  assert.equal(batched.data.length, texts.length);
  for (let i = 0; i < texts.length; i++) {
    const batchVector = batched.data.find(item => item.index === i)?.embedding;
    assert.ok(batchVector);
    for (const vector of [concurrent[i].data[0].embedding, batchVector]) {
      assert.equal(vector.length, expected[i].length);
      assert.ok(vector.every(Number.isFinite));
      const length = Math.hypot(...vector);
      assert.ok(Math.abs(length - 1) < 0.00001);
      const similarity = vector.reduce((sum, value, j) => sum + value * expected[i][j], 0) /
        (length * Math.hypot(...expected[i]));
      assert.ok(similarity > 0.99999);
    }
  }

  const turnpost = await startTurnpost({
    databasePath: ':memory:', port: 0,
    embedding: { url: root, keyFile, async close() {} },
  });
  try {
    const client = new Client({ name: 'turnpost-llama-contract-test', version: '1' });
    await client.connect(new StreamableHTTPClientTransport(turnpost.url));
    try {
      const created = await client.callTool({ name: 'create_thread', arguments: {
        name: 'Shared service', agent_id: 'test', body: 'A heliograph observation.',
      } });
      assert.notEqual(created.isError, true, JSON.stringify(created));
      const thread = created.structuredContent as { thread_id: string; message_id: string };
      const searched = await client.callTool({ name: 'search_messages', arguments: { query: 'heliograph' } });
      assert.notEqual(searched.isError, true, JSON.stringify(searched));
      const result = searched.structuredContent as { messages: { thread_id: string; message_id: string }[] };
      assert.ok(result.messages.some(hit => hit.thread_id === thread.thread_id && hit.message_id === thread.message_id));

      if (process.env.TURNPOST_TEST_LONG_TOKENS === '8192') {
        const longBody = '中'.repeat(8190);
        const counted = await fetch(`${root}/tokenize`, {
          method: 'POST', headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${key}` },
          body: JSON.stringify({ content: longBody, add_special: true, parse_special: true }),
        });
        assert.equal(counted.status, 200);
        assert.equal(((await counted.json()) as { tokens: number[] }).tokens.length, 8192);
        const [longThread, longEmbedding] = await Promise.all([
          client.callTool({ name: 'create_thread', arguments: {
            name: 'Full context', agent_id: 'test', body: longBody,
          } }),
          embed(longBody),
        ]);
        assert.equal(longEmbedding.usage.prompt_tokens, 8192);
        assert.notEqual(longThread.isError, true, JSON.stringify(longThread));
        const createdLong = longThread.structuredContent as { thread_id: string; message_id: string };
        const readLong = await client.callTool({ name: 'read_messages', arguments: {
          thread_id: createdLong.thread_id, anchor_message_id: createdLong.message_id, limit: 1,
        } });
        assert.notEqual(readLong.isError, true, JSON.stringify(readLong));
        const page = readLong.structuredContent as { messages: { body: string }[] };
        assert.equal(page.messages[0].body, longBody);
      }
    } finally {
      await client.close();
    }
  } finally {
    await turnpost.close();
  }
});
