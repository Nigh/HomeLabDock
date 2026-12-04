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
  <span class="node-mark" aria-hidden="true">
    {#if data.kind === 'host'}<svg viewBox="0 0 20 20"><rect x="3" y="2.5" width="14" height="6" rx="1"/><rect x="3" y="11.5" width="14" height="6" rx="1"/><path d="M6 5.5h.1M6 14.5h.1"/></svg>
    {:else if data.kind === 'server'}<svg viewBox="0 0 20 20"><path d="M3 17.5h14M4.5 17V7l5.5-4 5.5 4v10M8 17v-4h4v4"/><path d="M7.5 8.5h.1m4.8 0h.1"/></svg>
    {:else if data.kind === 'external'}<svg viewBox="0 0 20 20"><path d="M11 4h5v5M16 4 9 11M14 11v4a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h4"/></svg>
    {:else if data.kind === 'candidate'}<svg viewBox="0 0 20 20"><path d="m10 2.5 7.5 7.5-7.5 7.5L2.5 10 10 2.5Z"/><path d="M10 6.5v4m0 3h.1"/></svg>
    {:else}<svg viewBox="0 0 20 20"><rect x="3" y="3" width="14" height="5" rx="1"/><rect x="3" y="12" width="14" height="5" rx="1"/><path d="M6 5.5h.1m-.1 9h.1"/></svg>{/if}
  </span>
  <span class="node-copy"><strong>{data.name}</strong>{#if data.subtitle}<small>{data.subtitle}</small>{/if}</span>
  {#if data.status}<span class="node-state" class:state-healthy={data.status === 'healthy' || data.status === 'online' || data.status === 'running'} class:state-down={data.status === 'down' || data.status === 'offline' || data.status === 'unhealthy'} class:state-degraded={data.status === 'degraded'} class:state-maintenance={data.status === 'maintenance'} class:state-stale={data.status === 'stale'} class:state-unknown={data.status === 'unknown'}>{data.status}</span>{/if}
  {#if data.kind === 'host'}<button class="group-toggle nodrag nopan" type="button" aria-expanded={!data.collapsed} title={`${data.collapsed ? 'Expand' : 'Collapse'} ${data.name} services`} onclick={(event) => { event.stopPropagation(); data.toggle?.(); }}><span class="toggle-mark" aria-hidden="true">{data.collapsed ? '+' : '−'}</span><span>{data.count ?? 0}</span><span class="sr-only">{data.collapsed ? 'Expand' : 'Collapse'} {data.name} services</span></button>{/if}
  <Handle type="source" position={Position.Right} />
</div>

<style>
  .infra-node { width: 100%; height: 100%; display: flex; align-items: center; gap: 9px; padding: 9px 11px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); color: var(--text); box-shadow: 0 2px 7px #00000012; }
  .host-node { align-items: flex-start; padding-top: 12px; border-color: var(--line-strong); background: var(--surface); }
  .server-node { border-color: var(--line-strong); background: var(--surface); }
  .candidate-node { border-style: dashed; }
  .node-mark { flex: none; display: grid; width: 22px; height: 22px; place-items: center; color: var(--muted); }
  .node-mark svg { width: 20px; height: 20px; fill: none; stroke: currentColor; stroke-width: 1.4; stroke-linecap: round; stroke-linejoin: round; }
  .server-node .node-mark { color: var(--color-primary); }
  .node-copy { min-width: 0; display: grid; gap: 3px; flex: 1; }
  .node-copy strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: 13px; font-weight: 600; }
  .node-copy small { overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font-size: 11px; }
  .node-state { max-width: 96px; overflow: hidden; color: var(--muted); text-overflow: ellipsis; white-space: nowrap; font-size: 11px; }
  .node-state.state-healthy { color: var(--color-success); }
  .node-state.state-down { color: var(--color-error); }
  .node-state.state-degraded { color: var(--color-warning); }
  .node-state.state-maintenance { color: var(--color-warning); }
  .node-state.state-stale, .node-state.state-unknown { color: var(--color-warning); }
  .group-toggle { flex: none; display: flex; align-items: center; justify-content: center; gap: 4px; min-width: 44px; min-height: 44px; padding: 0 6px; border: 1px solid var(--line); border-radius: 6px; color: var(--text); background: var(--surface-raised); cursor: pointer; font-size: 12px; white-space: nowrap; }
  .group-toggle .toggle-mark { color: var(--color-primary); font-size: 17px; }
  .infra-node.selected { outline: 2px solid var(--color-focus); outline-offset: 2px; }
  :global(.svelte-flow__handle) { width: 7px; height: 7px; border: 1px solid var(--surface); background: var(--color-secondary); }
</style>
