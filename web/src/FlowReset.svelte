<script lang="ts">
  import { onMount } from 'svelte';
  import { useSvelteFlow } from '@xyflow/svelte';

  let { resetRevision, visible, mobileLayout }: { resetRevision: number; visible: boolean; mobileLayout: boolean } = $props();
  const flow = useSvelteFlow();
  let previous = '';
  let reducedMotion = $state(false);

  $effect(() => {
    const current = `${resetRevision}:${visible}:${mobileLayout}`;
    const duration = reducedMotion ? 0 : 250;
    if (visible && previous !== current) requestAnimationFrame(() => requestAnimationFrame(() => flow.fitView({ padding: mobileLayout ? '5%' : '18%', duration })));
    previous = current;
  });

  onMount(() => {
    const motion = window.matchMedia('(prefers-reduced-motion: reduce)');
    const updateMotion = () => reducedMotion = motion.matches;
    updateMotion();
    motion.addEventListener('change', updateMotion);
    const canvas = document.querySelector('.flow-canvas');
    if (!canvas) return () => motion.removeEventListener('change', updateMotion);
    let size = '';
    let frame = 0;
    const observer = new ResizeObserver(([entry]) => {
      const next = `${Math.round(entry.contentRect.width)}:${Math.round(entry.contentRect.height)}`;
      if (size && size !== next) {
        cancelAnimationFrame(frame);
        frame = requestAnimationFrame(() => flow.fitView({ padding: mobileLayout ? '5%' : '18%', duration: reducedMotion ? 0 : 180 }));
      }
      size = next;
    });
    observer.observe(canvas);
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
      motion.removeEventListener('change', updateMotion);
    };
  });
</script>
