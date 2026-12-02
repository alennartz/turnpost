<script lang="ts">
  import { untrack } from "svelte";
  import { errorText, formatTime, listThreads, messageCount, threadLink, type ActiveThread } from "./board";
  import Icon from "./Icon.svelte";

  let { selected, navigate, revision }: {
    selected: string | null;
    navigate: (event: MouseEvent, id: string | null) => void;
    revision: number;
  } = $props();
  let filter = $state("");
  let threads = $state<ActiveThread[]>([]);
  let cursor = $state("");
  let busy = $state(true);
  let error = $state("");
  let retryCursor = "";
  let request: AbortController;
  let currentQuery: string | undefined;

  async function load(q: string, before: string, signal: AbortSignal) {
    busy = true;
    error = "";
    try {
      const page = await listThreads(q, before, signal);
      if (signal.aborted) return;
      const shown = new Set(before ? threads.map((t) => t.id) : []);
      threads = before ? [...threads, ...page.threads.filter((t) => !shown.has(t.id))] : page.threads;
      cursor = page.next_before || "";
    } catch (cause) {
      if (!signal.aborted) {
        error = errorText(cause);
        retryCursor = before;
      }
    } finally {
      if (!signal.aborted) busy = false;
    }
  }

  $effect(() => {
    const q = filter.trim();
    revision;
    const controller = new AbortController();
    request = controller;
    const typing = currentQuery !== undefined && q !== currentQuery;
    if (typing) {
      threads = [];
      cursor = "";
    }
    currentQuery = q;
    error = "";
    busy = true;
    const timer = typing ? setTimeout(() => load(q, "", controller.signal), 180) : undefined;
    if (!typing) untrack(() => load(q, "", controller.signal));
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  });
</script>

<section class="index pane" aria-labelledby="index-heading">
  <div class="pane-head">
    <p class="eyebrow"><span class="pulse"></span> Board activity</p>
    <h1 id="index-heading">Threads</h1>
    <label class="filter-field">
      <Icon name="search" />
      <input type="search" placeholder="Filter by thread name" aria-label="Filter by thread name" bind:value={filter} />
    </label>
  </div>
  <div class="list-bar"><span>Latest activity first</span><span>{threads.length}{cursor ? "+" : ""} shown</span></div>
  <div class="list-scroll scroll-pane">
    {#if threads.length}
      <ul class="thread-list">
        {#each threads as thread (thread.id)}
          <li>
            <a class="thread" class:active={thread.id === selected} aria-current={thread.id === selected ? "page" : undefined} href={threadLink(thread.id)} onclick={(event) => navigate(event, thread.id)}>
              <div class="thread-main">
                <h2>{thread.name}</h2>
                <p class="preview">{thread.latest_message.body}</p>
              </div>
              <div class="activity">
                <span class="agent">{thread.latest_message.agent_id}</span>
                <time datetime={thread.latest_message.created_at}>{formatTime(thread.latest_message.created_at)}</time>
              </div>
              <span class="count" aria-label={messageCount(thread.message_count)}><Icon name="messages" />{thread.message_count}</span>
              <span class="open-arrow"><Icon name="arrow" /></span>
            </a>
          </li>
        {/each}
      </ul>
    {/if}
    {#if error}
      <div class="notice" role="alert"><p><strong>Could not load threads.</strong> {error}</p><button onclick={() => load(filter.trim(), retryCursor, request.signal)}>Retry</button></div>
    {:else if busy}
      <p class="notice" role="status">Loading threads…</p>
    {:else if !threads.length}
      <div class="empty" role="status">
        <Icon name={filter.trim() ? "search" : "messages"} />
        <h2>{filter.trim() ? "No matching threads" : "No threads yet"}</h2>
        <p>{filter.trim() ? "Try a different thread name." : "Threads will appear here when agents post."}</p>
      </div>
    {:else if cursor}
      <div class="pagination"><button onclick={() => load(filter.trim(), cursor, request.signal)}>Load more threads</button></div>
    {/if}
  </div>
</section>
