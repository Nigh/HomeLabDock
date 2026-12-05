<script lang="ts">
  import { Handle, Position } from '@xyflow/svelte';

  type NodeData = {
    kind: 'host' | 'domain' | 'endpoint' | 'server';
    name: string;
    subtitle?: string;
    status?: string;
  };

  let { data, selected = false }: { data: NodeData; selected?: boolean } = $props();
</script>

<div class="infra-node" class:host-node={data.kind === 'host'} class:domain-node={data.kind === 'domain'} class:endpoint-node={data.kind === 'endpoint'} class:server-node={data.kind === 'server'} class:selected>
  <Handle type="target" position={Position.Left} />
  <span class="node-mark" aria-hidden="true">
    {#if data.kind === 'host'}<svg viewBox="0 0 20 20"><rect x="3" y="2.5" width="14" height="6" rx="1"/><rect x="3" y="11.5" width="14" height="6" rx="1"/><path d="M6 5.5h.1M6 14.5h.1"/></svg>
    {:else if data.kind === 'server'}<svg viewBox="0 0 20 20"><path d="M3 17.5h14M4.5 17V7l5.5-4 5.5 4v10M8 17v-4h4v4"/><path d="M7.5 8.5h.1m4.8 0h.1"/></svg>
    {:else if data.kind === 'domain'}<svg viewBox="0 0 20 20"><circle cx="10" cy="10" r="7.25"/><path d="M3 10h14M10 2.75c2.2 2.05 3.3 4.47 3.3 7.25S12.2 15.2 10 17.25C7.8 15.2 6.7 12.78 6.7 10S7.8 4.8 10 2.75Z"/></svg>
    {:else}<svg viewBox="0 0 20 20"><path d="M11 4h5v5M16 4 9 11M14 11v4a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h4"/></svg>{/if}
  </span>
  <span class="node-copy"><strong>{data.name}</strong>{#if data.subtitle}<small>{data.subtitle}</small>{/if}</span>
  {#if data.status}<span class="node-state" class:state-healthy={data.status === 'online'} class:state-down={data.status === 'offline'} class:state-maintenance={data.status === 'maintenance'} class:state-stale={data.status === 'stale'} class:state-unknown={data.status === 'unknown'}>{data.status}</span>{/if}
  <Handle type="source" position={Position.Right} />
</div>

<style>
  .infra-node { width: 100%; height: 100%; display: flex; align-items: center; gap: 9px; padding: 9px 11px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); color: var(--text); box-shadow: 0 2px 7px #00000012; }
  .host-node, .server-node { background: var(--surface); }
  .domain-node { border-color: var(--color-secondary); }
  .endpoint-node { border-style: dashed; border-color: var(--color-warning); }
  .node-mark { flex: none; display: grid; width: 22px; height: 22px; place-items: center; color: var(--muted); }
  .node-mark svg { width: 20px; height: 20px; fill: none; stroke: currentColor; stroke-width: 1.4; stroke-linecap: round; stroke-linejoin: round; }
  .server-node .node-mark { color: var(--color-primary); }
  .node-copy { min-width: 0; display: grid; gap: 3px; flex: 1; }
  .node-copy strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 600; }
  .node-copy small { overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font-size: 11px; }
  .node-state { max-width: 96px; overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font-size: 11px; }
  .node-state.state-healthy { color: var(--color-success); }
  .node-state.state-down { color: var(--color-error); }
  .node-state.state-maintenance, .node-state.state-stale, .node-state.state-unknown { color: var(--color-warning); }
  .infra-node.selected { outline: 2px solid var(--color-focus); outline-offset: 2px; }
  :global(.svelte-flow__handle) { width: 7px; height: 7px; border: 1px solid var(--surface); background: var(--color-secondary); }
</style>
