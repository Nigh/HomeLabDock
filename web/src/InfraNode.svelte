<script lang="ts">
  import { Handle, Position } from '@xyflow/svelte';
  import { stateTone } from './topologyLayout';

  type NodeData = {
    kind: 'host' | 'domain' | 'endpoint' | 'server' | 'caddy_route' | 'docker_service';
    name: string;
    subtitle?: string;
    status?: string;
    mobileLayout?: boolean;
  };

  let { data, selected = false }: { data: NodeData; selected?: boolean } = $props();
</script>

<div class={`infra-node kind-${data.kind} tone-${stateTone(data.status)}`} class:selected>
  {#if data.mobileLayout}
    <Handle type="target" position={Position.Top} />
  {:else}
    <Handle type="target" position={Position.Left} />
  {/if}
  <span class="node-shape" aria-hidden="true">
    {#if data.kind === 'host'}<svg viewBox="0 0 24 24"><rect x="4" y="4" width="16" height="16" rx="2"/><path d="M8 9h.1M8 15h.1M12 9h4M12 15h4"/></svg>
    {:else if data.kind === 'server'}<svg viewBox="0 0 24 24"><path d="M4 20h16M5 19V9l7-5 7 5v10M9 20v-5h6v5"/><path d="M9 10h.1m5.8 0h.1"/></svg>
    {:else if data.kind === 'domain'}<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="8"/><path d="M4 12h16M12 4c2.5 2.2 3.7 4.9 3.7 8s-1.2 5.8-3.7 8c-2.5-2.2-3.7-4.9-3.7-8S9.5 6.2 12 4Z"/></svg>
    {:else if data.kind === 'caddy_route'}<svg viewBox="0 0 24 24"><path d="M5 8h12m-3-3 3 3-3 3M19 16H7m3-3-3 3 3 3"/></svg>
    {:else if data.kind === 'docker_service'}<svg viewBox="0 0 24 24"><path d="M4 8h5v4H4zm6 0h5v4h-5zm6 0h4v4h-4zM4 13h5v4H4zm6 0h5v4h-5zm6 0h4v3a2 2 0 0 1-2 2H8a4 4 0 0 1-4-4"/></svg>
    {:else}<svg viewBox="0 0 24 24"><path d="M13 5h6v6M19 5l-8 8m5 1v4a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V9a1 1 0 0 1 1-1h5"/></svg>{/if}
  </span>
  <strong class="node-name">{data.name}</strong>
  {#if data.subtitle}<small class="node-subtitle">{data.subtitle}</small>{/if}
  {#if data.status}<span class="node-state">{data.status}</span>{/if}
  {#if data.mobileLayout}
    <Handle type="source" position={Position.Bottom} />
  {:else}
    <Handle type="source" position={Position.Right} />
  {/if}
</div>

<style>
  .infra-node { position: relative; width: 100%; height: 100%; display: flex; flex-direction: column; align-items: center; gap: 3px; padding: 2px 7px; color: var(--text); text-align: center; }
  .node-shape { display: grid; flex: none; width: 48px; height: 48px; place-items: center; border: 2px solid var(--node-outline); border-radius: 10px; color: var(--node-outline); background: var(--surface); }
  .kind-domain .node-shape, .kind-caddy_route .node-shape { border-radius: 50%; }
  .kind-endpoint .node-shape { border-style: dashed; border-radius: 4px; }
  .kind-server .node-shape { border-radius: 50% 50% 8px 8px; }
  .kind-docker_service .node-shape { border-radius: 7px; }
  .node-shape svg { width: 26px; height: 26px; fill: none; stroke: currentColor; stroke-width: 1.5; stroke-linecap: round; stroke-linejoin: round; }
  .node-name { width: 100%; overflow: hidden; color: var(--text); font-size: 11px; font-weight: 600; text-overflow: ellipsis; white-space: nowrap; }
  .node-subtitle { width: 100%; max-height: 24px; overflow: hidden; color: var(--muted); font: 9px/1.3 var(--font-mono); text-overflow: ellipsis; }
  .node-state { color: var(--node-outline); font: 600 8px/1.2 var(--font-mono); letter-spacing: .04em; text-transform: uppercase; }
  .tone-success { --node-outline: var(--color-success); }
  .tone-warning { --node-outline: var(--color-warning); }
  .tone-error { --node-outline: var(--color-error); }
  .tone-neutral { --node-outline: var(--color-secondary); }
  .infra-node.selected .node-shape { outline: 2px solid var(--color-focus); outline-offset: 3px; }
  :global(.infra-node .svelte-flow__handle) { inset: auto; left: 50%; top: 26px; transform: translate(-50%, -50%); }
  :global(.svelte-flow__handle) { width: 8px; height: 8px; border: 1px solid var(--surface); background: var(--node-outline); opacity: 0; pointer-events: none; }
</style>
