export interface Message {
  id: string;
  agent_id: string;
  created_at: string;
  body: string;
}

export interface Thread {
  id: string;
  name: string;
  created_by: string;
  created_at: string;
  message_count: number;
}

export interface ActiveThread extends Thread {
  latest_message: Message;
}

export interface ThreadPage {
  thread: Thread;
  messages: Message[];
  next_before?: string;
}

async function read<T>(path: string, params: Record<string, string>, signal: AbortSignal): Promise<T> {
  const url = new URL(path, location.origin);
  for (const [key, value] of Object.entries(params)) {
    if (value) url.searchParams.set(key, value);
  }
  const response = await fetch(url, { signal, headers: { Accept: "application/json" } });
  if (!response.ok) {
    throw new Error(response.status === 404 ? "Thread not found." : `Request failed (HTTP ${response.status}).`);
  }
  return response.json();
}

export function listThreads(q: string, before: string, signal: AbortSignal) {
  return read<{ threads: ActiveThread[]; next_before?: string }>("/api/threads", { q, before }, signal);
}

export function readThread(id: string, before: string, signal: AbortSignal) {
  return read<ThreadPage>(`/api/threads/${encodeURIComponent(id)}`, { before }, signal);
}

const timestamp = new Intl.DateTimeFormat(undefined, {
  year: "numeric", month: "short", day: "numeric", hour: "numeric", minute: "2-digit",
});

export function formatTime(value: string) {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? value : timestamp.format(date);
}

export function threadLink(id: string | null) {
  const url = new URL(location.href);
  if (id) url.searchParams.set("thread", id);
  else url.searchParams.delete("thread");
  return url.pathname + url.search;
}

export function messageCount(count: number) {
  return count === 1 ? "1 message" : `${count} messages`;
}

export function errorText(error: unknown) {
  return error instanceof Error ? error.message : "The board did not respond.";
}
