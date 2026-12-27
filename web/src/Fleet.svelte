<script lang="ts">
  import { tick } from 'svelte';
  import { buildFleet, controlBlock, stale, type Host, type DeclaredService, type DeclaredConnection, type Discovery, type HealthState, type ServiceRow } from './fleet';
  import { nodeState } from './topologyLayout';

  let { hosts, services, connections, snapshots, health, unavailable, chooseHost, openTerminal, showLogs, editInventory, refresh, formatBytes, timeAgo }: {
    hosts: Host[]; services: DeclaredService[]; connections: DeclaredConnection[]; snapshots: Discovery[]; health: HealthState[]; unavailable: boolean;
    chooseHost: (id: string, service?: string) => void; openTerminal: (host: Host) => void; showLogs: (host: string, service: string) => void;
    editInventory: () => void; refresh: () => Promise<void>; formatBytes: (bytes: number) => string; timeAgo: (at: string) => string;
  } = $props();

  const categories = ['Services', 'Docker', 'PM2', 'Domains', 'Resources'] as const;
  let category = $state<typeof categories[number]>('Services');
  let search = $state('');
  let scope = $state('');
  let filter = $state('');
  let expanded = $state<Record<string, boolean>>({});
  let collapsed = $state<Record<string, boolean>>({});
  let inspected = $state('');
  let notice = $state('');
  let failed = $state(false);
  let pending = $state('');
  let awaitingSample = $state<Record<string, string>>({});
  let confirmDialog: HTMLDialogElement;
  type Action = 'start' | 'stop' | 'restart';
  let intent = $state.raw<{ row: ServiceRow; action: Action }>();
  const names = { start: 'Start', stop: 'Stop', restart: 'Restart' };
  const runtimes: Record<string, string> = { docker: 'Docker', pm2: 'PM2', frp: 'FRP', process: 'Process' };
  const fleet = $derived(buildFleet(hosts, services, connections, snapshots, health, Date.now()));
  const scoped = $derived(fleet.filter(({ host }) => !scope || scope === host.name));
  const term = $derived(search.trim().toLowerCase());
  const serviceView = $derived(category !== 'Resources' && category !== 'Domains');
  const visible = $derived.by(() => {
    return scoped.flatMap(group => {
      const { host } = group;
      const hostMatch = !term || [host.name, host.declared?.location, host.declared?.hostname, ...host.declared?.tags ?? []].join(' ').toLowerCase().includes(term);
      if (filter === 'connected' && !host.connected || filter === 'unknown' && host.connected) return [];
      const rows = group.rows.filter(row => {
        if (category === 'Docker' && row.runtime !== 'docker' || category === 'PM2' && row.runtime !== 'pm2') return false;
        if (serviceView && filter === 'running' && row.state !== 'running') return false;
        if (serviceView && filter === 'other' && !needsReview(row)) return false;
        return hostMatch || [row.name, row.runtime, row.declared?.name, row.declared?.id, row.observed?.image, row.observed?.compose_project, row.observed?.runtime_id, ...row.domains].join(' ').toLowerCase().includes(term);
      });
      const routes = group.routes.filter(item => hostMatch || [item.domain, item.source, item.host.name, item.upstream, ...item.targets.map(row => row.name)].join(' ').toLowerCase().includes(term));
      if (category === 'Domains' ? !routes.length : category === 'Resources' ? !hostMatch : !rows.length && (!hostMatch || category !== 'Services' || ['running','other'].includes(filter))) return [];
      return [{ ...group, rows, routes }];
    });
  });

  function needsReview(row: ServiceRow) {
    return ['dead', 'exited', 'paused', 'restarting', 'removing'].includes(row.state) || row.observed?.health === 'unhealthy' || ['down','degraded'].includes(row.probe);
  }

  function switchTo(next: typeof categories[number]) {
    window.scrollTo(0, 0);
    category = next;
    if (!serviceView && ['running', 'other'].includes(filter)) filter = '';
    collapsed = {};
    inspected = '';
  }

  function clearFilters() {
    scope = search = filter = '';
    collapsed = {};
  }

  async function inspectTarget(row: ServiceRow) {
    switchTo('Services');
    clearFilters();
    scope = row.host.name;
    expanded[`host:${scope}`] = true;
    inspected = `${scope}/${row.key}`;
    await tick();
    document.querySelector<HTMLButtonElement>('.service-name[aria-expanded="true"]')?.focus();
  }

  async function requestAction(row: ServiceRow, action: Action) {
    if (pending) return;
    if (action === 'start') return perform(row, action);
    intent = { row, action };
    await tick();
    confirmDialog.showModal();
  }

  async function perform(row: ServiceRow, action: Action) {
    confirmDialog.close();
    const group = fleet.find(group => group.host.id === row.host.id);
    const id = row.observed!.runtime_id;
    const current = group?.rows.find(candidate => candidate.observed?.runtime_id === id && candidate.runtime === 'docker');
    if (pending || unavailable || !group || controlBlock(group.host, group.snapshot, Date.now()) || current?.state !== row.state) {
      failed = true;
      notice = 'Container or connection changed. Refresh and check the target before retrying.';
      return;
    }
    pending = `${row.host.id}/${id}`;
    notice = '';
    failed = false;
    try {
      const response = await fetch(`/api/nodes/${encodeURIComponent(row.host.id)}/docker`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ container_id: id, action })
      });
      if (!response.ok) throw new Error(await response.text() || 'Docker request failed.');
      notice = `${names[action]} completed for ${row.name} on ${row.host.name}.`;
      // Engine confirmation arrives before the Client finishes its next discovery.
      if (group.snapshot) awaitingSample[pending] = group.snapshot.collected_at;
    } catch (error) {
      failed = true;
      notice = `${row.host.name} / ${row.name}: ${error instanceof Error ? error.message : 'Check the connection.'} Check status before retrying.`;
    } finally {
      const target = pending;
      await refresh();
      pending = '';
      if (awaitingSample[target] && snapshots.find(s => s.host === row.host.name)?.collected_at === awaitingSample[target]) {
        await new Promise(resolve => setTimeout(resolve, 1000));
        await refresh();
      }
    }
  }
</script>

{#snippet gauge(label: string, value?: number)}
  <div class="gauge">
    <span>{label}</span><strong>{value == null ? '—' : `${value.toFixed(1)}%`}</strong>
    {#if value != null}<div class="track" aria-hidden="true"><i style:width={`${Math.min(value, 100)}%`}></i></div>{/if}
  </div>
{/snippet}

<section class="fleet" aria-label="Host workspace">
  <div class="fleet-tools">
    <label class="fleet-search">
      <svg viewBox="0 0 20 20" aria-hidden="true"><circle cx="8.5" cy="8.5" r="5.5"/><path d="m13 13 4 4"/></svg>
      <input type="search" aria-label="Search hosts, services or domains" placeholder="Search hosts, services or domains" bind:value={search} oninput={() => collapsed = {}} />
    </label>
    <select aria-label="Host" bind:value={scope} onchange={() => collapsed = {}}>
      <option value="">All hosts</option>
      {#each hosts as host}<option value={host.name}>{host.name}</option>{/each}
    </select>
    <select aria-label="Status filter" bind:value={filter} onchange={() => collapsed = {}}>
      <option value="">All states</option>
      {#if serviceView}<option value="running">Running</option><option value="other">Stopped or failing</option>{/if}
      <option value="connected">Connected hosts</option><option value="unknown">Unknown / stale hosts</option>
    </select>
    {#if scope || term || filter}<button class="clear" onclick={clearFilters}>Clear</button>{/if}
  </div>
  <div class="fleet-tabs" role="group" aria-label="Host views">
    {#each categories as tab}
      <button aria-pressed={category === tab} onclick={() => switchTo(tab)}>{tab}</button>
    {/each}
  </div>
  {#if notice}
    <div class="notice" role="status" class:failed>{notice}<button onclick={() => notice = ''}>Dismiss</button></div>
  {/if}
  {#if category === 'Domains'}<p class="explanation">Configured routes and declared endpoints. A match does not verify reachability.</p>{/if}
  {#each visible as group (group.host.name)}
    {@const {host, snapshot, rows, routes} = group}
    {@const key = `host:${host.name}`}
    {@const stats = host.metrics}
    {@const status = host.id ? nodeState(host) : 'unknown'}
    {@const block = unavailable ? 'Server unavailable' : controlBlock(host, snapshot, Date.now())}
    {@const old = snapshot && stale(snapshot.collected_at, Date.now())}
    {@const limit = !term && !scope && !filter && category === 'Services' && !expanded[key] ? 6 : rows.length}
    <section class="host-group" aria-label={host.name}>
      <header class="host-head">
        <div class="identity">
          <h2><button class="fold" aria-expanded={!collapsed[key]} onclick={() => collapsed[key] = !collapsed[key]}>
            <svg viewBox="0 0 20 20" aria-hidden="true"><path d="m6 8 4 4 4-4"/></svg>{host.name}
          </button></h2>
          <span class="connection"><i class="status-dot {status}"></i>{!host.id ? 'Not enrolled' : status === 'online' ? 'Connected' : status === 'stale' ? 'Stale' : 'Unknown'}</span>
          {#if host.declared?.maintenance}<span class="caution">Maintenance</span>{/if}
          <div class="meta">{[host.declared?.location, host.declared?.hostname !== host.name ? host.declared?.hostname : '', host.declared?.tags?.join(' · ')].filter(Boolean).join(' · ')}</div>
        </div>
        <div class="gauges">
          {@render gauge('CPU', stats?.cpu_percent)}{@render gauge('Memory', stats?.memory_used_percent)}{@render gauge('Disk', stats?.disk_used_percent)}
          {#if stats}<time datetime={stats.collected_at} class:caution={stale(stats.collected_at, Date.now())}>{stale(stats.collected_at, Date.now()) ? 'Stale · ' : ''}{timeAgo(stats.collected_at)}</time>{:else}<span>No samples</span>{/if}
        </div>
        <div class="host-actions">
          {#if host.id}
            <button disabled={!host.connected || unavailable} aria-label={`Open SSH terminal on ${host.name}`} onclick={() => openTerminal(host)}>SSH</button>
            <button aria-label={`View details for ${host.name}`} onclick={() => chooseHost(host.id)}>Details</button>
          {:else}<button onclick={editInventory}>Inventory</button>{/if}
        </div>
      </header>
      {#if !collapsed[key]}
        {#if category === 'Resources'}
          <div class="totals">
            {#if stats}
              <span>Load (1m) <b>{stats.load_1.toFixed(2)}</b></span><span>Uptime <b>{Math.floor(stats.uptime_seconds / 3600)}h {Math.floor(stats.uptime_seconds / 60) % 60}m</b></span>
              <span>Memory free <b>{formatBytes(stats.memory_available_bytes)} / {formatBytes(stats.memory_total_bytes)}</b></span>
              {#if stats.disk_available_bytes != null && stats.disk_total_bytes}<span>Disk free <b>{formatBytes(stats.disk_available_bytes)} / {formatBytes(stats.disk_total_bytes)}</b></span>{/if}
            {:else}No host metrics received.{/if}
          </div>
        {:else}
          <div class="snapshot-line">
            <span>{category === 'Domains' ? `${routes.length} route${routes.length === 1 ? '' : 's'}` : `${rows.length} service${rows.length === 1 ? '' : 's'}`}</span>
            {#if snapshot?.collected_at && !snapshot.collected_at.startsWith('0001-')}<time class:caution={old} datetime={snapshot.collected_at}>{old ? 'Stale · ' : 'Observed '}{timeAgo(snapshot.collected_at)}</time>{/if}
            {#if snapshot?.collector_status === 'error'}<span class="caution">Collection incomplete: {snapshot.collector_error || 'Check the Client.'}</span>
            {:else if snapshot?.collector_status === 'disabled'}<span>Discovery disabled{snapshot.services.length ? ' · last known data' : ''}</span>
            {:else if !snapshot}<span>No runtime observations</span>{/if}
            {#if serviceView && block && rows.some(row => row.observed?.runtime === 'docker')}
              <details><summary>Docker read only</summary>{block}</details>
            {/if}
          </div>
          {#if category === 'Domains'}
            <div class="route-grid grid-heading" aria-hidden="true"><span>Domain</span><span>Source</span><span>Upstream</span><span>Backend</span></div>
            {#each routes as route}
              <div class="route-grid data-row">
                <strong>{route.domain}</strong>
                <div>{route.source}<small>{route.host.name}{route.observedAt ? ` · ${timeAgo(route.observedAt)}` : ''}</small></div>
                <code>{route.upstream}</code>
                <div>{#each route.targets as target}
                  <button class="link" onclick={() => inspectTarget(target)}>{target.host.name} / {target.name}</button>
                {:else}<span class="muted">Unresolved</span>{/each}</div>
              </div>
            {/each}
          {:else if rows.length}
            <div class="service-grid grid-heading" aria-hidden="true"><span>Service</span><span>Status</span><span>CPU</span><span>Memory</span><span>{category === 'PM2' ? 'Lifecycle' : 'Domains'}</span><span>Actions</span></div>
            {#each limit < rows.length ? rows.slice(0, limit) : rows as row (row.key)}
              {@const item = row.observed}
              {@const id = `${host.name}/${row.key}`}
              {@const target = `${host.id}/${item?.runtime_id}`}
              <div class="service-grid data-row" class:inspected={inspected === id} class:unmeasured={!row.metric}>
                <button class="service-name" aria-expanded={inspected === id} onclick={() => inspected = inspected === id ? '' : id}>
                  <strong>{row.name}</strong><small>{runtimes[row.runtime] ?? row.runtime}{item?.compose_project ? ` · ${item.compose_project}` : item?.runtime === 'pm2' ? ` · ${item.runtime_id}` : ''}</small>
                </button>
                <div class="state" class:caution={needsReview(row)} class:good={row.state === 'running' && !needsReview(row) && !old && snapshot?.collector_status === 'ok'}>
                  {item ? row.state : 'Declared only'}
                  {#if item?.health}<small>{item.health}</small>{/if}
                  {#if row.probe}<small>Probe: {row.probe}</small>{/if}
                  {#if row.declared?.maintenance}<small>Maintenance</small>{/if}
                </div>
                <span class="reading cpu">{row.metric?.cpu_percent == null ? '—' : `${row.metric.cpu_percent.toFixed(1)}%`}</span>
                <span class="reading ram">{row.metric ? formatBytes(row.metric.memory_used_bytes) : '—'}</span>
                <div class="domains">
                  {#if category === 'PM2'}
                    <span>{item?.restart_count == null ? 'Restarts unknown' : `${item.restart_count} restarts`}</span>
                    {#if item?.started_at}<small>Started {timeAgo(item.started_at)}</small>{/if}
                  {/if}
                  {#each row.domains as domain}
                    <button class="link" onclick={() => { switchTo('Domains'); search = domain; }}>{domain}</button>
                  {:else}{#if category !== 'PM2'}<span class="muted">—</span>{/if}{/each}
                </div>
                <div class="actions">
                  {#if item && host.id}<button aria-label={`Logs for ${row.name} on ${host.name}`} onclick={() => showLogs(host.name, item.compose_service || item.name)}>Logs</button>{/if}
                  {#if item?.runtime === 'docker' && !block && /^[0-9a-f]{64}$/.test(item.runtime_id)}
                    {#if pending === target}<span role="status">Working…</span>
                    {:else if snapshot && awaitingSample[target] === snapshot.collected_at}<span role="status">Updating status…</span>
                    {:else if ['created','exited'].includes(item.state)}<button class="start" disabled={!!pending} aria-label={`Start ${row.name} on ${host.name}`} onclick={() => requestAction(row, 'start')}>Start</button>
                    {:else if item.state === 'running'}
                      <button disabled={!!pending} aria-label={`Restart ${row.name} on ${host.name}`} onclick={() => requestAction(row, 'restart')}>Restart</button>
                      <button class="stop" disabled={!!pending} aria-label={`Stop ${row.name} on ${host.name}`} onclick={() => requestAction(row, 'stop')}>Stop</button>
                    {/if}
                  {:else if !item}<button onclick={editInventory}>Inventory</button>{/if}
                </div>
              </div>
              {#if inspected === id}
                <div class="expanded-row">
                  {#if row.declared}<span>Declared: {row.declared.name} · {row.declared.id}</span>{/if}
                  {#if item}
                    {#if item.image}<code>{item.image}</code>{/if}<code>{item.runtime_id}</code>
                    {#if item.published_ports?.length}<span>Host TCP: {item.published_ports.join(', ')}</span>{/if}
                    {#if item.ports?.length}<span>Ports: {item.ports.join(', ')}</span>{/if}
                    {#if item.started_at}<span>Started {new Date(item.started_at).toLocaleString()}</span>{/if}
                    {#if item.restart_count != null}<span>Restarts: {item.restart_count}</span>{/if}
                    {#if item.exit_code != null}<span>Exit code: {item.exit_code}</span>{/if}
                    {#if item.description}<span>{item.description}</span>{/if}
                    {#if item.runtime !== 'frp'}<button class="link" onclick={() => chooseHost(host.id, item.id)}>Resource history</button>{/if}
                  {:else}No matching runtime observation.{/if}
                </div>
              {/if}
            {/each}
            {#if rows.length > 6 && !term && !scope && !filter && category === 'Services'}
              <button class="show-rest" onclick={() => expanded[key] = !expanded[key]}>{expanded[key] ? 'Show fewer' : `Show all ${rows.length} services`}</button>
            {/if}
          {:else}<p class="no-services">{host.id ? 'No services reported. Check discovery settings on the Client.' : 'Enroll a Client with this host name to collect observations.'}</p>{/if}
        {/if}
      {/if}
    </section>
  {:else}
    <div class="empty-surface">
      <h2>No matching {category === 'Domains' ? 'domains' : category === 'Resources' ? 'hosts' : 'services'}</h2>
      {#if term || filter || scope}<button class="link" onclick={clearFilters}>Clear filters</button>{/if}
      {#if category === 'PM2'}<p>Set HOMELABDOCK_PM2_HOMES or mount a snapshot at HOMELABDOCK_PM2_SNAPSHOT on the Client.</p>
      {:else if category === 'Docker'}<p>Configure HOMELABDOCK_DOCKER_SOCKET on the Client to discover containers.</p>
      {:else if category === 'Domains'}<p>Check your inventory endpoints, Docker labels, FRP or HOMELABDOCK_CADDYFILE configuration.</p>{/if}
    </div>
  {/each}
</section>

<dialog class="enroll-dialog" bind:this={confirmDialog} aria-labelledby="action-title" onclose={() => intent = undefined}>
  {#if intent}
    <h2 id="action-title">{names[intent.action]} {intent.row.name}?</h2>
    <p>This interrupts the container on <strong>{intent.row.host.name}</strong> ({intent.row.observed?.runtime_id.slice(0, 12)}).</p>
    <div class="dialog-actions">
      <button class="refresh-button" onclick={() => confirmDialog.close()}>Cancel</button>
      <button class="primary-button" onclick={() => intent && perform(intent.row, intent.action)}>{names[intent.action]} container</button>
    </div>
  {/if}
</dialog>
