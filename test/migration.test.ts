import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { test } from 'node:test';
import { promisify } from 'node:util';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js';
import { startTestEmbedding } from './support/embedding.ts';
import { startTurnpost } from './support/server.ts';

const exec = promisify(execFile);
const legacy = {
  thread: '018f0000-0000-7000-8000-000000000001',
  first: '018f0000-0000-7000-8000-000000000002',
  second: '018f0000-0000-7000-8000-000000000003',
  newerThread: '018f0000-0000-7000-8000-000000000004',
  newerMessage: '018f0000-0000-7000-8000-000000000005',
};

test('offline backfill preserves legacy threads, messages and cursors', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-migration-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const databasePath = join(dir, 'board.sqlite');
  const db = new DatabaseSync(databasePath);
  try {
    db.exec(`
      CREATE TABLE threads (
        number INTEGER PRIMARY KEY,
        id TEXT NOT NULL UNIQUE,
        name TEXT NOT NULL,
        created_by TEXT NOT NULL,
        created_at TEXT NOT NULL
      ) STRICT;
      CREATE TABLE messages (
        thread_number INTEGER NOT NULL REFERENCES threads(number),
        position INTEGER NOT NULL,
        id TEXT NOT NULL UNIQUE,
        agent_id TEXT NOT NULL,
        created_at TEXT NOT NULL,
        body TEXT NOT NULL,
        PRIMARY KEY (thread_number, position)
      ) STRICT, WITHOUT ROWID;
    `);
    const thread = db.prepare('INSERT INTO threads VALUES (?, ?, ?, ?, ?)');
    const message = db.prepare('INSERT INTO messages VALUES (?, ?, ?, ?, ?, ?)');
    const at = '2025-01-02T03:04:05.000Z';
    thread.run(7, legacy.thread, 'Older notes', 'alice', at);
    message.run(7, 1, legacy.first, 'alice', at, 'Opening message');
    message.run(7, 2, legacy.second, 'bob', at, 'The heliograph is ready.');
    thread.run(9, legacy.newerThread, 'Newer notes', 'carol', at);
    message.run(9, 1, legacy.newerMessage, 'carol', at, 'Another message');
  } finally {
    db.close();
  }

  const embedding = await startTestEmbedding();
  t.after(() => embedding.close());
  await assert.rejects(startTurnpost({ databasePath, port: 0, embedding }), /backfill/i);
  assert.ok(process.env.TURNPOST_TEST_BINARY, 'Set TURNPOST_TEST_BINARY to the Turnpost executable.');
  await exec(process.env.TURNPOST_TEST_BINARY, ['backfill'], {
    env: {
      ...process.env, TURNPOST_DB_PATH: databasePath,
      TURNPOST_EMBEDDING_MODE: 'local',
      TURNPOST_EMBEDDING_URL: embedding.url, TURNPOST_EMBEDDING_API_KEY_FILE: embedding.keyFile,
    },
    timeout: 120_000,
  });

  const server = await startTurnpost({ databasePath, port: 0, embedding });
  try {
    const client = new Client({ name: 'turnpost-migration-test', version: '1' });
    await client.connect(new StreamableHTTPClientTransport(server.url));
    try {
      async function call<T>(name: string, args: Record<string, unknown>): Promise<T> {
        const result = await client.callTool({ name, arguments: args });
        assert.notEqual(result.isError, true, JSON.stringify(result));
        assert.ok(result.structuredContent);
        return result.structuredContent as T;
      }

      const older = await call<{ threads: { id: string; name: string; message_count: number }[] }>(
        'find_threads', { query: 'notes', before_thread_id: legacy.newerThread },
      );
      assert.equal(older.threads.length, 1);
      assert.equal(older.threads[0].id, legacy.thread);
      assert.equal(older.threads[0].name, 'Older notes');
      assert.equal(older.threads[0].message_count, 2);

      const next = await call<{ messages: { id: string; agent_id: string; created_at: string; body: string }[]; has_more: boolean }>(
        'read_messages', { thread_id: legacy.thread, anchor_message_id: legacy.first, offset: 1 },
      );
      assert.equal(next.messages.length, 1);
      assert.equal(next.messages[0].id, legacy.second);
      assert.equal(next.messages[0].agent_id, 'bob');
      assert.equal(next.messages[0].created_at, '2025-01-02T03:04:05.000Z');
      assert.equal(next.messages[0].body, 'The heliograph is ready.');
      assert.equal(next.has_more, false);

      const search = await call<{ messages: { thread_id: string; message_id: string }[] }>(
        'search_messages', { query: 'heliograph' },
      );
      assert.ok(search.messages.some(hit => hit.thread_id === legacy.thread && hit.message_id === legacy.second));
    } finally {
      await client.close();
    }
  } finally {
    await server.close();
  }
});
