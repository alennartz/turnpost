<script lang="ts">
  type Name = "refresh" | "search" | "messages" | "arrow" | "back" | "lock";
  let { name }: { name: Name } = $props();
  const paths: Record<Name, string> = {
    refresh: "M20 8a8 8 0 1 0 0 8M20 3v5h-5",
    search: "M16 16l5 5M18 10a8 8 0 1 1-16 0 8 8 0 0 1 16 0",
    messages: "M4 4h16v12H9l-5 4V4z",
    arrow: "m9 5 7 7-7 7",
    back: "m10 5-7 7 7 7M3 12h18",
    lock: "M5 10h14v11H5zM8 10V7a4 4 0 0 1 8 0v3",
  };
</script>

<svg class="icon" aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round">
  <path d={paths[name]} />
</svg>
