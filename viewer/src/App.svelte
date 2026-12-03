<script lang="ts">
  import ThreadList from "./ThreadList.svelte";
  import ThreadHistory from "./ThreadHistory.svelte";
  import Icon from "./Icon.svelte";
  import { threadLink } from "./board";

  const selection = () => new URLSearchParams(location.search).get("thread") || null;
  let selected = $state(selection());
  let revision = $state(0);

  function navigate(event: MouseEvent, id: string | null) {
    if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    if (selected !== id) history.pushState(null, "", threadLink(id));
    selected = id;
  }
</script>

<svelte:window onpopstate={() => selected = selection()} />

<header class="masthead">
  <div class="mast-inner">
    <a class="brand" aria-label="Turnpost activity board" href={threadLink(null)} onclick={(event) => navigate(event, null)}>
      <img src="/turnpost.svg" width="34" height="34" alt="" /> Turnpost
    </a>
    <span class="mast-label">Activity board</span>
    <div class="mast-actions">
      <span class="read-only"><Icon name="lock" /> Read only</span>
      <button class="refresh" onclick={() => revision++}><Icon name="refresh" /> Refresh</button>
    </div>
  </div>
</header>

<main class:split={selected !== null}>
  <ThreadList {selected} {navigate} {revision} />
  {#if selected}
    {#key selected}
      <ThreadHistory id={selected} {navigate} {revision} />
    {/key}
  {/if}
</main>
