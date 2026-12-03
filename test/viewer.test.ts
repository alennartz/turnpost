import assert from 'node:assert/strict';
import { mkdtemp, rm } from 'node:fs/promises';
import { get } from 'node:http';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { startTurnpost } from './support/server.ts';

test('the viewer serves the board without exposing the agent endpoint', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-viewer-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const server = await startTurnpost({ databasePath: join(dir, 'board.sqlite'), port: 0, viewer: true });
  try {
    const { viewerUrl } = server;
    assert.ok(viewerUrl);
    const home = await fetch(viewerUrl);
    assert.equal(home.status, 200);
    assert.match(home.headers.get('content-type') ?? '', /text\/html/);
    assert.match(await home.text(), /<title>[^<]*\bTurnpost\b[^<]*<\/title>/);
    const threads = await fetch(new URL('/api/threads', viewerUrl));
    assert.equal(threads.status, 200);
    assert.deepEqual((await threads.json()).threads, []);
    assert.equal((await fetch(new URL('/mcp', viewerUrl))).status, 404);
    assert.equal((await fetch(new URL('/mcp', viewerUrl), { method: 'POST' })).status, 405);
    assert.equal((await fetch(new URL('/api/threads', server.url))).status, 404);
    const foreignHostStatus = await new Promise<number | undefined>((resolve, reject) => {
      get(viewerUrl, { headers: { host: 'untrusted.example' } }, response => {
        response.resume();
        resolve(response.statusCode);
      }).on('error', reject);
    });
    assert.equal(foreignHostStatus, 403);
  } finally {
    await server.close();
  }
});
