<script lang="ts">
  import { Handle, Position } from '@xyflow/svelte';

  type NodeData = {
    kind: 'host' | 'service' | 'external' | 'candidate' | 'server';
    name: string;
    subtitle?: string;
    status?: string;
    count?: number;
    collapsed?: boolean;
    toggle?: () => void;
  };

  let { data, selected = false }: { data: NodeData; selected?: boolean } = $props();
</script>

<div class="infra-node" class:host-node={data.kind === 'host'} class:service-node={data.kind === 'service'} class:external-node={data.kind === 'external'} class:candidate-node={data.kind === 'candidate'} class:server-node={data.kind === 'server'} class:selected>
  <Handle type="target" position={Position.Left} />
  <span class="node-mark" aria-hidden="true">{data.kind === 'host' ? '▤' : data.kind === 'server' ? '⌂' : data.kind === 'external' ? '↗' : data.kind === 'candidate' ? '◇' : '◈'}</span>
  <span class="node-copy"><strong>{data.name}</strong>{#if data.subtitle}<small>{data.subtitle}</small>{/if}</span>
  {#if data.status}<span class="node-state" class:state-healthy={data.status === 'healthy' || data.status === 'online' || data.status === 'running'} class:state-down={data.status === 'down' || data.status === 'offline' || data.status === 'unhealthy'} class:state-degraded={data.status === 'degraded'} class:state-maintenance={data.status === 'maintenance'}>{data.status}</span>{/if}
  {#if data.kind === 'host'}<button class="group-toggle nodrag nopan" type="button" aria-expanded={!data.collapsed} aria-label={`${data.collapsed ? 'Expand' : 'Collapse'} ${data.name} services`} onclick={(event) => { event.stopPropagation(); data.toggle?.(); }}>{data.collapsed ? '+' : '−'} <span>{data.count ?? 0}</span></button>{/if}
  <Handle type="source" position={Position.Right} />
</div>

<style>
  .infra-node { width: 100%; height: 100%; display: flex; align-items: center; gap: 8px; padding: 9px 11px; border: 1px solid var(--line-strong); border-radius: 7px; background: var(--surface); color: var(--text); box-shadow: 0 2px 7px #00000012; }
  .host-node { align-items: flex-start; padding-top: 12px; border-color: var(--color-primary); background: color-mix(in srgb, var(--surface-raised) 90%, var(--color-primary) 10%); }
  .server-node { color: var(--color-primary-content); border-color: var(--color-primary); background: var(--color-primary); }
  .candidate-node { border-style: dashed; }
  .node-mark { flex: none; color: var(--color-primary); font: 16px var(--font-mono); }
  .server-node .node-mark, .server-node .node-copy small { color: inherit; }
  .node-copy { min-width: 0; display: grid; gap: 3px; flex: 1; }
  .node-copy strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 10px; font-weight: 620; }
  .node-copy small { overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font: 8px var(--font-mono); }
  .node-state { max-width: 78px; overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font: 8px var(--font-mono); }
  .node-state.state-healthy { color: var(--color-success); }
  .node-state.state-down { color: var(--color-error); }
  .node-state.state-degraded { color: var(--color-warning); }
  .node-state.state-maintenance { color: var(--color-warning); }
  .server-node .node-state { color: inherit; }
  .group-toggle { flex: none; display: flex; align-items: center; gap: 4px; min-height: 24px; padding: 0 5px; border: 1px solid var(--line); border-radius: 4px; color: var(--text); background: var(--surface); cursor: pointer; font: 10px var(--font-mono); }
  .group-toggle span { color: var(--muted); font-size: 8px; }
  .infra-node.selected { outline: 2px solid var(--color-focus); outline-offset: 2px; }
  :global(.svelte-flow__handle) { width: 7px; height: 7px; border: 1px solid var(--surface); background: var(--color-secondary); }
</style>
