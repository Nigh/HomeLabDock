<script lang="ts">
  import { onMount } from 'svelte';
  import { useSvelteFlow } from '@xyflow/svelte';

  let { resetRevision, visible, mobileLayout }: { resetRevision: number; visible: boolean; mobileLayout: boolean } = $props();
  const flow = useSvelteFlow();
  let previous = '';

  $effect(() => {
    const current = `${resetRevision}:${visible}:${mobileLayout}`;
    if (visible && previous !== current) requestAnimationFrame(() => requestAnimationFrame(() => flow.fitView({ padding: mobileLayout ? '5%' : '18%', duration: 250 })));
    previous = current;
  });

  onMount(() => {
    const canvas = document.querySelector('.flow-canvas');
    if (!canvas) return;
    let size = '';
    let frame = 0;
    const observer = new ResizeObserver(([entry]) => {
      const next = `${Math.round(entry.contentRect.width)}:${Math.round(entry.contentRect.height)}`;
      if (size && size !== next) {
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(() => flow.fitView({ padding: mobileLayout ? '5%' : '18%', duration: 180 }));
      }
      size = next;
    });
    observer.observe(canvas);
    return () => { observer.disconnect(); cancelAnimationFrame(frame); };
  });
</script>
