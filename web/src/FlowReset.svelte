<script lang="ts">
  import { useSvelteFlow } from '@xyflow/svelte';

  let { resetRevision, visible }: { resetRevision: number; visible: boolean } = $props();
  const flow = useSvelteFlow();
  let previous = '';

  $effect(() => {
    const current = `${resetRevision}:${visible}`;
    if (visible && previous !== current) requestAnimationFrame(() => flow.fitView({ padding: 0.18, duration: 250 }));
    previous = current;
  });
</script>
