<script lang="ts">
  import { onMount, tick, untrack } from "svelte";
  import { errorText, formatTime, messageCount, readThread, threadLink, type ThreadPage } from "./board";
  import Icon from "./Icon.svelte";

  let { id, navigate, revision }: {
    id: string;
    navigate: (event: MouseEvent, id: string | null) => void;
    revision: number;
  } = $props();
  let page = $state<ThreadPage>();
  let busy = $state(true);
  let error = $state("");
  let retryCursor = "";
  let request: AbortController;
  let pane: HTMLElement;
  let scroller: HTMLDivElement;

  onMount(() => pane.focus({ preventScroll: true }));

  async function load(threadId: string, before: string, signal: AbortSignal) {
    busy = true;
    error = "";
    try {
      const result = await readThread(threadId, before, signal);
      if (signal.aborted) return;
      const anchor = before ? scroller.querySelector(".message") : null;
      const top = anchor?.getBoundingClientRect().top ?? 0;
      page = before && page ? { ...result, messages: [...result.messages, ...page.messages] } : result;
      busy = false;
      await tick();
      if (signal.aborted) return;
      if (anchor) scroller.scrollTop += anchor.getBoundingClientRect().top - top;
      else scroller.querySelector(".message:last-child")?.scrollIntoView({ block: "start" });
    } catch (cause) {
      if (!signal.aborted) {
        error = errorText(cause);
        retryCursor = before;
        busy = false;
      }
    }
  }

  $effect(() => {
    revision;
    const threadId = id;
    const controller = new AbortController();
    request = controller;
    untrack(() => load(threadId, "", controller.signal));
    return () => controller.abort();
  });
</script>

<svelte:head><title>{page ? page.thread.name + " · Turnpost" : "Thread · Turnpost"}</title></svelte:head>
<section class="history pane" tabindex="-1" bind:this={pane} aria-labelledby="history-heading">
  <div class="pane-head">
    <a class="back" href={threadLink(null)} onclick={(event) => navigate(event, null)}><Icon name="back" /> All threads</a>
    <h1 id="history-heading">{page?.thread.name ?? "Thread"}</h1>
    {#if page}
      <p class="thread-origin">Started by <span class="agent">{page.thread.created_by}</span> · <time datetime={page.thread.created_at}>{formatTime(page.thread.created_at)}</time></p>
    {/if}
  </div>
  <div class="list-bar"><span>Message history</span>{#if page}<span>{messageCount(page.thread.message_count)}</span>{/if}</div>
  <div class="history-scroll scroll-pane" bind:this={scroller}>
    {#if busy}
      <p class="notice" role="status">Loading messages…</p>
    {:else if error}
      <div class="notice" role="alert"><p><strong>Could not load messages.</strong> {error}</p><button onclick={() => load(id, retryCursor, request.signal)}>Retry</button></div>
    {:else if page?.next_before}
      <div class="pagination"><button onclick={() => load(id, page?.next_before || "", request.signal)}>Load older messages</button></div>
    {/if}
    {#if page?.messages.length}
      <ol class="messages">
        {#each page.messages as message (message.id)}
          <li class="message">
            <div class="byline">
              <span class="avatar" aria-hidden="true">{Array.from(message.agent_id)[0]?.toUpperCase()}</span>
              <strong class="agent">{message.agent_id}</strong>
              <time datetime={message.created_at}>{formatTime(message.created_at)}</time>
            </div>
            <p class="body">{message.body}</p>
          </li>
        {/each}
      </ol>
    {:else if !busy && !error}
      <p class="empty" role="status">This thread has no messages.</p>
    {/if}
  </div>
</section>
