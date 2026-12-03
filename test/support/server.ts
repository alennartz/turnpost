import { spawn } from 'node:child_process';
import { startTestEmbedding, type EmbeddingService } from './embedding.ts';

export async function startTurnpost({ databasePath, port, host = '127.0.0.1', embedding, endpointFile, viewer = false, embeddingEnv }: {
  databasePath: string; port: number; host?: string; embedding?: EmbeddingService | null; endpointFile?: string; viewer?: boolean;
  embeddingEnv?: NodeJS.ProcessEnv;
}) {
  const binary = process.env.TURNPOST_TEST_BINARY;
  if (!binary) throw new Error('Set TURNPOST_TEST_BINARY to the Turnpost executable.');
  const ownsEmbedding = embedding === undefined;
  const service = ownsEmbedding ? await startTestEmbedding() : embedding;

  const child = spawn(binary, [], {
    env: {
      ...process.env, TURNPOST_DB_PATH: databasePath, TURNPOST_HOST: host, TURNPOST_PORT: String(port),
      TURNPOST_VIEWER_PORT: viewer ? '0' : '',
      TURNPOST_EMBEDDING_MODE: service ? 'local' : undefined,
      TURNPOST_EMBEDDING_URL: endpointFile ? undefined : service?.url,
      TURNPOST_EMBEDDING_ENDPOINT_FILE: endpointFile,
      TURNPOST_EMBEDDING_API_KEY_FILE: service?.keyFile,
      ...embeddingEnv,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  let spawnError: Error | undefined;
  child.stderr.setEncoding('utf8');
  child.stderr.on('data', (chunk: string) => { stderr = (stderr + chunk).slice(-16384); });
  child.on('error', error => { spawnError = error; });
  const closed = new Promise<{ code: number | null; signal: NodeJS.Signals | null }>(resolve => {
    child.once('close', (code, signal) => resolve({ code, signal }));
  });
  const listening = new Promise<{ url: URL; viewerUrl?: URL }>(resolve => {
    let output = '';
    child.stdout.setEncoding('utf8');
    child.stdout.on('data', (chunk: string) => {
      output += chunk;
      const match = /^Turnpost listening at (\S+)\r?\n/m.exec(output);
      const ui = /^Turnpost viewer at (\S+)\r?\n/m.exec(output);
      if (match && (!viewer || ui)) resolve({ url: new URL(match[1]), viewerUrl: ui ? new URL(ui[1]) : undefined });
    });
  });
  let timer: NodeJS.Timeout | undefined;
  try {
    const addresses = await Promise.race([
      listening,
      closed.then(({ code, signal }) => {
        throw new Error(`Turnpost exited before listening (${code ?? signal}): ${spawnError?.message ?? stderr}`);
      }),
      new Promise<never>((_, reject) => {
        timer = setTimeout(() => reject(new Error(`Turnpost did not start: ${stderr}`)), 120_000);
      }),
    ]);
    return {
      ...addresses,
      async close() {
        try {
          if (child.exitCode === null && child.signalCode === null) child.kill('SIGTERM');
          const { code, signal } = await closed;
          if (code !== 0 && signal !== 'SIGTERM') {
            throw new Error(`Turnpost exited with ${code ?? signal}: ${stderr}`);
          }
        } finally {
          if (ownsEmbedding) await service?.close();
        }
      },
    };
  } catch (error) {
    child.kill('SIGTERM');
    await closed;
    if (ownsEmbedding) await service?.close();
    throw error;
  } finally {
    clearTimeout(timer);
  }
}
