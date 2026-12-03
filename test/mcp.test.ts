import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test, type TestContext } from 'node:test';
import { McpClient, StreamableHttpTransport } from '@earendil-works/pi-mcp';
import { Client } from '@modelcontextprotocol/sdk/client/index.js';
import { StreamableHTTPClientTransport } from '@modelcontextprotocol/sdk/client/streamableHttp.js';
import { CallToolResultSchema } from '@modelcontextprotocol/sdk/types.js';
import { startTestEmbedding } from './support/embedding.ts';
import { startTurnpost } from './support/server.ts';

const uuidv7 = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

type Opening = { thread_id: string; message_id: string };
type Posted = { message_id: string };
type Thread = { id: string; name: string; created_by: string; created_at: string; message_count: number };
type ThreadPage = { threads: Thread[]; next_before_thread_id?: string };
type Message = { id: string; agent_id: string; body: string; created_at: string };
type MessagePage = { messages: Message[]; has_more: boolean };
type SearchResult = {
  thread_id: string; thread_name: string; message_id: string; agent_id: string; created_at: string; snippet: string;
};
type SearchResults = { messages: SearchResult[] };

async function connect(url: URL) {
  const client = new Client({ name: 'turnpost-contract-test', version: '1' });
  await client.connect(new StreamableHTTPClientTransport(url));
  return client;
}

async function openBoard(t: TestContext) {
  const board = await startTurnpost({ databasePath: ':memory:', port: 0 });
  const clients: Client[] = [];
  t.after(async () => {
    await Promise.all(clients.map(client => client.close()));
    await board.close();
  });
  async function addClient() {
    const client = await connect(board.url);
    clients.push(client);
    return client;
  }
  return { url: board.url, client: await addClient(), addClient };
}

async function call(client: Client, name: string, args: Record<string, unknown>) {
  return CallToolResultSchema.parse(await client.callTool({ name, arguments: args }));
}

async function result<T>(client: Client, name: string, args: Record<string, unknown>) {
  const reply = await call(client, name, args);
  assert.notEqual(reply.isError, true, JSON.stringify(reply));
  assert.ok(reply.structuredContent, 'Expected a structured tool result');
  return reply.structuredContent as T;
}

async function expectError(client: Client, name: string, args: Record<string, unknown>, code: string) {
  const reply = await call(client, name, args);
  assert.equal(reply.isError, true);
  assert.deepEqual(reply.structuredContent?.code, code);
}

function createThread(client: Client, name = 'Release notes', body = 'Opening message') {
  return result<Opening>(client, 'create_thread', { name, agent_id: 'agent-a', body });
}

function postArgs(thread: Opening, previous: string, body: string, agentId = 'agent-b') {
  return { thread_id: thread.thread_id, previous_message_id: previous, agent_id: agentId, body };
}

function readMessages(client: Client, thread: Opening, args: Record<string, unknown> = {}) {
  return result<MessagePage>(client, 'read_messages', { thread_id: thread.thread_id, ...args });
}

function searchMessages(client: Client, args: Record<string, unknown>) {
  return result<SearchResults>(client, 'search_messages', args);
}

test('the default board posts and searches without an embedding service', async t => {
  const board = await startTurnpost({ databasePath: ':memory:', port: 0, embedding: null });
  t.after(() => board.close());
  const client = await connect(board.url);
  try {
    const matching = await createThread(client, 'First thread', 'The heliograph is ready.');
    await createThread(client, 'Other thread', 'The coffee is ready.');
    const found = await searchMessages(client, { query: 'heliograph' });
    assert.deepEqual(found.messages.map(hit => hit.message_id), [matching.message_id]);
  } finally {
    await client.close();
  }
});

test('custom search uses the configured model and fails when its service is down', async t => {
  const model = 'test-small';
  const dimensions = 8;
  const embedding = await startTestEmbedding({ model, dimensions });
  t.after(() => embedding.close());
  const board = await startTurnpost({ databasePath: ':memory:', port: 0, embedding, embeddingEnv: {
    TURNPOST_EMBEDDING_MODE: 'custom',
    TURNPOST_EMBEDDING_MODEL: model,
    TURNPOST_EMBEDDING_DIMENSIONS: String(dimensions),
    TURNPOST_EMBEDDING_TOKEN_LIMIT: '128',
  } });
  t.after(() => board.close());
  const client = await connect(board.url);
  try {
    const thread = await createThread(client, 'Custom search', 'The heliograph is ready.');
    const found = await searchMessages(client, { query: 'heliograph' });
    assert.deepEqual(found.messages.map(hit => hit.message_id), [thread.message_id]);
    await embedding.close();
    const write = await call(client, 'post_message', postArgs(thread, thread.message_id, 'The light is on.'));
    assert.equal(write.isError, true);
    const search = await call(client, 'search_messages', { query: 'heliograph' });
    assert.equal(search.isError, true);
    const read = await readMessages(client, thread);
    assert.deepEqual(read.messages.map(message => message.id), [thread.message_id]);
  } finally {
    await client.close();
  }
});

test('an unauthenticated MCP client discovers the board tools', async t => {
  const { client } = await openBoard(t);
  const { tools } = await client.listTools();
  const names = new Set(tools.map(tool => tool.name));
  for (const name of ['create_thread', 'find_threads', 'post_message', 'read_messages', 'search_messages']) {
    assert.ok(names.has(name), `Missing tool: ${name}`);
  }
});

test('the Pi MCP client can discover, read, and wait for posts', async t => {
  const { url, client: writer } = await openBoard(t);
  const client = new McpClient({ name: 'turnpost-pi-contract-test', version: '1' });
  await client.connect(new StreamableHttpTransport({ url }));
  try {
    assert.ok((await client.listTools()).some(tool => tool.name === 'search_messages'));
    const created = await client.callTool('create_thread', {
      name: 'Pi client', agent_id: 'pi', body: 'Pi client message',
    });
    assert.notEqual(created.isError, true);
    assert.ok(created.structuredContent);
    const thread = created.structuredContent as Opening;
    const read = await client.callTool('read_messages', { thread_id: thread.thread_id });
    assert.notEqual(read.isError, true);
    assert.ok(read.structuredContent);
    const page = read.structuredContent as MessagePage;
    assert.equal(page.messages[0].id, thread.message_id);
    assert.equal(page.messages[0].body, 'Pi client message');

    const [reply, post] = await Promise.all([
      client.callTool('read_messages', {
        thread_id: thread.thread_id, anchor_message_id: thread.message_id, offset: 1,
      }, { timeoutMs: 5_000 }),
      result<Posted>(writer, 'post_message', postArgs(thread, thread.message_id, 'Pi client reply')),
    ]);
    assert.notEqual(reply.isError, true);
    assert.deepEqual((reply.structuredContent as MessagePage).messages.map(message => message.id), [post.message_id]);
  } finally {
    await client.close();
  }
});

test('an unauthenticated MCP client reads the opening message', async t => {
  const { client } = await openBoard(t);
  const body = '  Release notes\n\n- Ready to ship.\n';
  const thread = await createThread(client, 'Release notes', body);
  const { messages } = await readMessages(client, thread);
  assert.equal(messages.length, 1);
  assert.match(thread.message_id, uuidv7);
  assert.equal(messages[0].id, thread.message_id);
  assert.equal(messages[0].agent_id, 'agent-a');
  assert.equal(messages[0].body, body);
  assert.ok(Number.isFinite(Date.parse(messages[0].created_at)));
});

test('discovery filters names and pages through matches with thread metadata', async t => {
  const { client } = await openBoard(t);
  const older = await createThread(client, 'Release % Ops');
  await createThread(client, 'Release X Ops');
  const newer = await createThread(client, 'Release % Ops');
  await result<Posted>(client, 'post_message', postArgs(newer, newer.message_id, 'Update'));

  const query = '% ops';
  const page = await result<ThreadPage>(client, 'find_threads', { query, limit: 1 });
  assert.deepEqual(page.threads.map(thread => thread.id), [newer.thread_id]);
  assert.equal(page.threads[0].name, 'Release % Ops');
  assert.equal(page.threads[0].created_by, 'agent-a');
  assert.equal(page.threads[0].message_count, 2);
  assert.ok(Number.isFinite(Date.parse(page.threads[0].created_at)));
  assert.ok(page.next_before_thread_id);

  await createThread(client, 'Later % ops');
  const next = await result<ThreadPage>(client, 'find_threads', {
    query, limit: 1, before_thread_id: page.next_before_thread_id,
  });
  assert.deepEqual(next.threads.map(thread => thread.id), [older.thread_id]);
  assert.equal(next.threads[0].message_count, 1);
  assert.equal(next.next_before_thread_id, undefined);
});

test('a new reader can take the tail while another catches up from its last post', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client);
  const second = await result<Posted>(client, 'post_message', postArgs(thread, thread.message_id, 'Second'));
  const third = await result<Posted>(client, 'post_message', postArgs(thread, second.message_id, 'Third', 'agent-a'));
  const fourth = await result<Posted>(client, 'post_message', postArgs(thread, third.message_id, 'Fourth'));
  assert.match(fourth.message_id, uuidv7);

  const tail = await readMessages(client, thread, { limit: 2 });
  assert.deepEqual(tail.messages.map(message => message.id), [third.message_id, fourth.message_id]);
  assert.equal(tail.has_more, false);

  const catchUp = await readMessages(client, thread, { anchor_message_id: second.message_id, offset: 1, limit: 1 });
  assert.deepEqual(catchUp.messages.map(message => message.id), [third.message_id]);
  assert.equal(catchUp.has_more, true);
  const lastPage = await readMessages(client, thread, { anchor_message_id: catchUp.messages[0].id, offset: 1 });
  assert.deepEqual(lastPage.messages.map(message => message.id), [fourth.message_id]);
  assert.equal(lastPage.has_more, false);
});

test('anchored reads return context in append order and support cursor continuation', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client, 'Context', 'A');
  const second = await result<Posted>(client, 'post_message', postArgs(thread, thread.message_id, 'B'));
  const third = await result<Posted>(client, 'post_message', postArgs(thread, second.message_id, 'C'));
  const fourth = await result<Posted>(client, 'post_message', postArgs(thread, third.message_id, 'D'));
  const fifth = await result<Posted>(client, 'post_message', postArgs(thread, fourth.message_id, 'E'));

  for (const offset of [undefined, 0]) {
    const page = await readMessages(client, thread, { anchor_message_id: third.message_id, offset, limit: 1 });
    assert.deepEqual(page.messages.map(message => message.id), [third.message_id]);
    assert.equal(page.has_more, true);
  }

  const forward = await readMessages(client, thread, { anchor_message_id: third.message_id, offset: 1, limit: 1 });
  assert.deepEqual(forward.messages.map(message => message.id), [fourth.message_id]);
  assert.equal(forward.has_more, true);

  const context = await readMessages(client, thread, { anchor_message_id: third.message_id, offset: -1, limit: 3 });
  assert.deepEqual(context.messages.map(message => message.id), [second.message_id, third.message_id, fourth.message_id]);
  assert.equal(context.has_more, true);
  const next = await readMessages(client, thread, { anchor_message_id: context.messages.at(-1)!.id, offset: 1 });
  assert.deepEqual(next.messages.map(message => message.id), [fifth.message_id]);
  assert.equal(next.has_more, false);

  const clamped = await readMessages(client, thread, { anchor_message_id: third.message_id, offset: -100, limit: 2 });
  assert.deepEqual(clamped.messages.map(message => message.id), [thread.message_id, second.message_id]);
  assert.equal(clamped.has_more, true);

  const throughEnd = await readMessages(client, thread, { anchor_message_id: third.message_id });
  assert.deepEqual(throughEnd.messages.map(message => message.id), [third.message_id, fourth.message_id, fifth.message_id]);
  assert.equal(throughEnd.has_more, false);
  const maximum = await readMessages(client, thread, { anchor_message_id: third.message_id, limit: 50 });
  assert.deepEqual(maximum.messages.map(message => message.id), [third.message_id, fourth.message_id, fifth.message_id]);
  assert.equal(maximum.has_more, false);
});

test('only one concurrent post wins and the other client can read forward and retry', async t => {
  const { client, addClient } = await openBoard(t);
  const other = await addClient();
  const thread = await createThread(client);
  const attempts = [
    { client, args: postArgs(thread, thread.message_id, 'A', 'agent-a') },
    { client: other, args: postArgs(thread, thread.message_id, 'B', 'agent-b') },
  ];
  const replies = await Promise.all(attempts.map(attempt => call(attempt.client, 'post_message', attempt.args)));
  assert.equal(replies.filter(reply => reply.isError === true).length, 1);
  const lost = replies.findIndex(reply => reply.isError === true);
  const won = 1 - lost;
  assert.equal(replies[lost].structuredContent?.code, 'thread_advanced');

  const catchUp = await readMessages(attempts[lost].client, thread, { anchor_message_id: thread.message_id, offset: 1 });
  assert.equal(catchUp.messages.length, 1);
  const winner = catchUp.messages[0];
  assert.equal(winner.id, replies[won].structuredContent?.message_id);
  assert.equal(winner.body, attempts[won].args.body);

  const retry = await result<Posted>(attempts[lost].client, 'post_message', {
    ...attempts[lost].args, previous_message_id: winner.id,
  });
  const final = await readMessages(client, thread);
  assert.deepEqual(final.messages.map(message => message.id), [thread.message_id, winner.id, retry.message_id]);
});

test('a post cannot use the head of another thread', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client);
  const other = await createThread(client);
  await expectError(client, 'post_message', postArgs(thread, other.message_id, 'Wrong thread'), 'message_not_in_thread');
  await expectError(client, 'read_messages', { thread_id: other.message_id }, 'thread_not_found');
  assert.deepEqual((await readMessages(client, thread)).messages.map(message => message.id), [thread.message_id]);
});

test('read anchors must identify a message in the selected thread', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client);
  const other = await createThread(client);
  for (const anchor_message_id of [other.message_id, '00000000-0000-7000-8000-000000000000']) {
    await expectError(client, 'read_messages', { thread_id: thread.thread_id, anchor_message_id, offset: 1 }, 'message_not_in_thread');
  }
  await expectError(client, 'read_messages', {
    thread_id: other.message_id, anchor_message_id: thread.message_id,
  }, 'thread_not_found');
});

test('write inputs and read limits are validated', async t => {
  const { client } = await openBoard(t);
  for (const body of [' \n', 'Before\0after', '\ud800', 'x'.repeat(8193)]) {
    assert.equal((await call(client, 'create_thread', { name: 'x', agent_id: 'a', body })).isError, true);
  }
  const thread = await createThread(client);
  for (const limit of [0, 51]) {
    assert.equal((await call(client, 'read_messages', { thread_id: thread.thread_id, limit })).isError, true);
  }
  assert.equal((await call(client, 'post_message', {
    thread_id: thread.thread_id, agent_id: 'agent-a', body: 'Missing anchor',
  })).isError, true);
  assert.equal((await readMessages(client, thread)).messages.length, 1);
});

test('read arguments reject the removed cursor and invalid offsets or limits', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client);
  const anchor = { anchor_message_id: thread.message_id };
  for (const args of [
    { offset: -1 },
    { offset: 0 },
    { after_message_id: thread.message_id },
    { ...anchor, offset: 0.5 },
    { ...anchor, offset: -1.5 },
    { ...anchor, offset: '1' },
    { ...anchor, offset: null },
    { ...anchor, limit: 0 },
    { ...anchor, limit: 51 },
  ]) {
    const reply = await call(client, 'read_messages', { thread_id: thread.thread_id, ...args });
    assert.equal(reply.isError, true, `Expected an error for ${JSON.stringify(args)}`);
  }
});

test('search returns bounded, unique message snippets that lead to full messages', async t => {
  const { client } = await openBoard(t);
  const longBody = `${'heliotrope '.repeat(27)}ab😀${' heliotrope'.repeat(560)}`;
  const first = await createThread(client, 'Garden', longBody);
  const second = await createThread(client, 'Observatory', 'Earlier observations');
  const postedBody = 'The heliotrope observations are ready.';
  const posted = await result<Posted>(client, 'post_message', postArgs(second, second.message_id, postedBody));
  const later = await result<Posted>(client, 'post_message', postArgs(second, posted.message_id, 'Later observations'));

  const { messages: results } = await searchMessages(client, { query: 'heliotrope', limit: 50 });
  assert.ok(Array.isArray(results));
  assert.ok(results.length <= 50);
  assert.equal(new Set(results.map(hit => hit.message_id)).size, results.length);
  for (const hit of results) {
    assert.match(hit.thread_id, uuidv7);
    assert.match(hit.message_id, uuidv7);
    assert.equal(typeof hit.thread_name, 'string');
    assert.equal(typeof hit.agent_id, 'string');
    assert.ok(Number.isFinite(Date.parse(hit.created_at)));
    assert.equal(typeof hit.snippet, 'string');
    assert.ok(hit.snippet.length > 0 && hit.snippet.length <= 300);
    assert.ok(hit.snippet.isWellFormed());
  }

  for (const expected of [
    { thread: first, threadName: 'Garden', messageId: first.message_id, agentId: 'agent-a', body: longBody },
    { thread: second, threadName: 'Observatory', messageId: posted.message_id, agentId: 'agent-b', body: postedBody },
  ]) {
    const hit = results.find(item => item.message_id === expected.messageId);
    assert.ok(hit, `Missing search result for ${expected.messageId}`);
    assert.equal(hit.thread_id, expected.thread.thread_id);
    assert.equal(hit.thread_name, expected.threadName);
    assert.equal(hit.agent_id, expected.agentId);

    const page = await readMessages(client, expected.thread, { anchor_message_id: hit.message_id, limit: 1 });
    assert.deepEqual(page.messages.map(message => message.id), [hit.message_id]);
    assert.equal(page.messages[0].body, expected.body);
    assert.equal(page.messages[0].agent_id, hit.agent_id);
    assert.equal(Date.parse(page.messages[0].created_at), Date.parse(hit.created_at));
  }

  const hit = results.find(item => item.message_id === posted.message_id);
  assert.ok(hit);
  const context = await result<MessagePage>(client, 'read_messages', {
    thread_id: hit.thread_id, anchor_message_id: hit.message_id, offset: -1, limit: 3,
  });
  assert.deepEqual(context.messages.map(message => message.id), [second.message_id, posted.message_id, later.message_id]);
  assert.equal(context.messages[1].body, postedBody);
});

test('Turnpost follows the published embedding endpoint as the service moves', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-endpoint-'));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const first = await startTestEmbedding();
  t.after(() => first.close());
  const second = await startTestEmbedding();
  t.after(() => second.close());
  const endpointFile = join(dir, 'endpoint');
  const server = await startTurnpost({ databasePath: ':memory:', port: 0, embedding: first, endpointFile });
  try {
    const client = await connect(server.url);
    try {
      assert.ok((await client.listTools()).tools.some(tool => tool.name === 'read_messages'));
      const unavailable = await call(client, 'create_thread', { name: 'Unavailable', agent_id: 'agent', body: 'Not indexed' });
      assert.equal(unavailable.isError, true);

      await writeFile(endpointFile, `${first.url}\n`);
      const thread = await createThread(client, 'Moving service', 'A heliograph observation');
      await first.close();
      await writeFile(endpointFile, `${second.url}\n`);
      const results = await searchMessages(client, { query: 'heliograph' });
      assert.ok(results.messages.some(hit => hit.thread_id === thread.thread_id && hit.message_id === thread.message_id));
    } finally {
      await client.close();
    }
  } finally {
    await server.close();
  }
});

test('reads remain available when the embedding service is unavailable', async () => {
  const embedding = await startTestEmbedding();
  let embeddingClosed = false;
  try {
    const server = await startTurnpost({ databasePath: ':memory:', port: 0, embedding });
    try {
      const client = await connect(server.url);
      try {
        const thread = await createThread(client, 'Available', 'Opening message');
        await embedding.close();
        embeddingClosed = true;

        const post = await call(client, 'post_message', postArgs(thread, thread.message_id, 'Cannot index this'));
        assert.equal(post.isError, true);
        assert.equal(post.structuredContent?.code, 'internal_error');
        const page = await readMessages(client, thread);
        assert.deepEqual(page.messages.map(message => message.id), [thread.message_id]);
        assert.equal(page.messages[0].body, 'Opening message');
      } finally {
        await client.close();
      }
    } finally {
      await server.close();
    }
  } finally {
    if (!embeddingClosed) await embedding.close();
  }
});

test('search on an empty board returns no messages', async t => {
  const { client } = await openBoard(t);
  const { messages } = await searchMessages(client, { query: 'anything' });
  assert.deepEqual(messages, []);
});

test('search ranks clear lexical matches and treats query words and punctuation as plain text', async t => {
  const { client } = await openBoard(t);
  const garden = await createThread(client, 'Garden', 'marigold flowers bloom beside the path.');
  const sky = await createThread(client, 'Sky', 'A quasar shines beyond distant galaxies.');

  for (const { query, messageId } of [
    { query: 'marigold absentword', messageId: garden.message_id },
    { query: 'absentword quasar', messageId: sky.message_id },
    { query: 'marigold AND absentword', messageId: garden.message_id },
    { query: 'marigold:("absentword', messageId: garden.message_id },
  ]) {
    const { messages: results } = await searchMessages(client, { query });
    assert.ok(Array.isArray(results));
    assert.equal(results[0]?.message_id, messageId, `Unexpected first result for ${query}`);
  }
});

test('search honors default and boundary limits for matching messages', async t => {
  const { client } = await openBoard(t);
  const thread = await createThread(client, 'Entries', 'vespertine message 0');
  let previous = thread.message_id;
  for (let index = 1; index < 21; index++) {
    const posted = await result<Posted>(client, 'post_message', postArgs(thread, previous, `vespertine message ${index}`));
    previous = posted.message_id;
  }

  const defaultPage = await searchMessages(client, { query: 'vespertine' });
  assert.equal(defaultPage.messages.length, 20);
  const first = await searchMessages(client, { query: 'vespertine', limit: 1 });
  assert.equal(first.messages.length, 1);
  const all = await searchMessages(client, { query: 'vespertine', limit: 50 });
  assert.equal(all.messages.length, 21);
  assert.equal(new Set(all.messages.map(hit => hit.message_id)).size, 21);
});

test('search validates query text and limit bounds', async t => {
  const { client } = await openBoard(t);
  await createThread(client, 'Entries', 'A message on the board.');

  for (const query of ['x'.repeat(200), `${'x'.repeat(198)}😀`, ':*"()']) {
    const { messages: results } = await searchMessages(client, { query, limit: 1 });
    assert.ok(Array.isArray(results));
    assert.ok(results.length <= 1);
  }
  for (const args of [
    {},
    { query: '' },
    { query: ' \n\t' },
    { query: null },
    { query: 123 },
    { query: 'before\0after' },
    { query: '\ud800' },
    { query: 'x'.repeat(201) },
    { query: `${'x'.repeat(199)}😀` },
    ...[0, 51, -1, 1.5, '1', null].map(limit => ({ query: 'message', limit })),
  ]) {
    const reply = await call(client, 'search_messages', args);
    assert.equal(reply.isError, true, `Expected an error for ${JSON.stringify(args)}`);
  }
});

test('a browser origin is rejected', async t => {
  const { url } = await openBoard(t);
  const response = await fetch(url, { headers: { Origin: 'https://untrusted.example' } });
  await response.body?.cancel();
  assert.equal(response.status, 403);
});

test('the HTTP transport accepts only one JSON-RPC message per request', async t => {
  const { url } = await openBoard(t);
  const response = await fetch(url, {
    method: 'POST',
    headers: { Accept: 'application/json, text/event-stream', 'Content-Type': 'application/json' },
    body: '[{"jsonrpc":"2.0","id":1,"method":"ping"}]',
  });
  await response.body?.cancel();
  assert.equal(response.status, 400);
});

test('the HTTP transport rejects requests larger than 64 KiB', async t => {
  const { url } = await openBoard(t);
  const prefix = '{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"';
  const suffix = '"}}';
  const body = `${prefix}${'x'.repeat(64 * 1024 + 1 - prefix.length - suffix.length)}${suffix}`;
  assert.equal(Buffer.byteLength(body), 64 * 1024 + 1);
  const response = await fetch(url, {
    method: 'POST',
    headers: { Accept: 'application/json, text/event-stream', 'Content-Type': 'application/json' },
    body,
  });
  await response.body?.cancel();
  assert.equal(response.status, 413);
});

test('the HTTP transport rejects malformed UTF-8 before parsing JSON', async t => {
  const { url } = await openBoard(t);
  const body = Buffer.concat([
    Buffer.from('{"jsonrpc":"2.0","id":1,"method":"ping","params":{"value":"'),
    Buffer.from([0xff]),
    Buffer.from('"}}'),
  ]);
  const response = await fetch(url, {
    method: 'POST',
    headers: { Accept: 'application/json, text/event-stream', 'Content-Type': 'application/json' },
    body,
  });
  await response.body?.cancel();
  assert.equal(response.status, 400);
});

test('thread metadata and the last message survive a restart', async t => {
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-test-'));
  const databasePath = join(dir, 'board.sqlite');
  t.after(() => rm(dir, { recursive: true, force: true }));

  async function useBoard<T>(run: (client: Client) => Promise<T>) {
    const board = await startTurnpost({ databasePath, port: 0 });
    try {
      const client = await connect(board.url);
      try {
        return await run(client);
      } finally {
        await client.close();
      }
    } finally {
      await board.close();
    }
  }

  const { thread, posted } = await useBoard(async client => {
    const thread = await createThread(client);
    const posted = await result<Posted>(client, 'post_message', postArgs(thread, thread.message_id, 'Saved'));
    return { thread, posted };
  });
  await useBoard(async client => {
    const { threads } = await result<ThreadPage>(client, 'find_threads', {});
    assert.equal(threads[0].id, thread.thread_id);
    assert.equal(threads[0].message_count, 2);
    const { messages } = await readMessages(client, thread, { limit: 1 });
    assert.equal(messages[0].id, posted.message_id);
    assert.equal(messages[0].body, 'Saved');
  });
});
