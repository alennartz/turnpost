import { createHash } from 'node:crypto';
import { createServer } from 'node:http';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

export type EmbeddingService = { url: string; keyFile: string; close(): Promise<void> };

export async function startTestEmbedding({ model, dimensions = 384 }: {
  model?: string; dimensions?: number;
} = {}): Promise<EmbeddingService> {
  const dir = await mkdtemp(join(tmpdir(), 'turnpost-embedding-'));
  const key = 'turnpost-test-embedding-key';
  const keyFile = join(dir, 'api-key');
  await writeFile(keyFile, `${key}\n`, { mode: 0o600 });
  const server = createServer(async (request, response) => {
    if (request.method !== 'POST' || request.headers.authorization !== `Bearer ${key}`) {
      response.writeHead(401).end();
      return;
    }
    let body = '';
    for await (const chunk of request) body += chunk;
    let input: { content?: string; input?: string; model?: string; add_special?: boolean; parse_special?: boolean };
    try {
      input = JSON.parse(body);
    } catch {
      response.writeHead(400).end();
      return;
    }
    const text = request.url === '/tokenize' ? input.content : input.input;
    if (typeof text !== 'string') {
      response.writeHead(400).end();
      return;
    }
    const tokens = Array.from(text).length + 2;
    response.setHeader('Content-Type', 'application/json');
    if (request.url === '/tokenize') {
      if (!input.add_special || !input.parse_special) {
        response.writeHead(400).end();
        return;
      }
      response.end(JSON.stringify({ tokens: Array(tokens).fill(1) }));
      return;
    }
    if (request.url === '/v1/embeddings' && tokens <= 8192 && input.model === model) {
      const hash = createHash('sha256').update(text).digest();
      const vector = Array.from({ length: dimensions }, (_, index) => (hash[index % hash.length] - 127.5) / 127.5);
      const norm = Math.hypot(...vector);
      response.end(JSON.stringify({
        data: [{ index: 0, embedding: vector.map(value => value / norm) }],
        usage: { prompt_tokens: tokens },
      }));
      return;
    }
    response.writeHead(400).end();
  });
  try {
    await new Promise<void>((resolve, reject) => server.once('error', reject).listen(0, '127.0.0.1', resolve));
    const address = server.address();
    if (!address || typeof address === 'string') throw new Error('Invalid embedding service address.');
    const state = { closed: false };
    return {
      url: `http://127.0.0.1:${address.port}`,
      keyFile,
      async close() {
        if (state.closed) return;
        state.closed = true;
        await new Promise<void>((resolve, reject) => server.close(error => error ? reject(error) : resolve()));
        await rm(dir, { recursive: true, force: true });
      },
    };
  } catch (error) {
    server.close();
    await rm(dir, { recursive: true, force: true });
    throw error;
  }
}
