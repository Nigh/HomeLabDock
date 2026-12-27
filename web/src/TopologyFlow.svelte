<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { Background, BackgroundVariant, Controls, MiniMap, Position, SvelteFlow, type Edge, type Node } from '@xyflow/svelte';
  import '@xyflow/svelte/dist/style.css';
  import InfraNode from './InfraNode.svelte';
  import FlowReset from './FlowReset.svelte';
import { relatedOperationalKnowledge, type OperationFile } from './operationLinks';
import { connectionHealthProbeNames, dependencyLayers, displayState, frpConfiguredLinks, healthProbeNames, healthState, linkRuntimeCandidates, nodeState, observedServiceLinks } from './topologyLayout';

  type Host = { id: string; name: string; hostname?: string; location?: string; description?: string; ssh_user?: string; access_routes?: string[]; addresses?: string[]; maintenance?: boolean };
  type ClientNode = { id: string; name: string; connected: boolean; last_seen: string };
  type Service = { id: string; name: string; host_id?: string; external?: boolean; type: string; runtime?: string; runtime_id?: string; description?: string; purpose?: string; config_files?: string[]; endpoints?: string[]; ports?: number[]; tags?: string[]; criticality?: string; maintenance?: boolean; depends_on?: string[]; health_check?: { type: string; target: string; probe_host_id?: string; probe_host_ids?: string[]; timeout_seconds?: number } };
  type Connection = { id: string; source: string; destination: string; direction?: string; type: string; protocol?: string; source_port?: number; destination_port?: number; logical_dependency?: boolean; underlying_transport?: string; intermediary_connections?: string[]; health_check?: { type: string; target: string; probe_host_id?: string; probe_host_ids?: string[]; timeout_seconds?: number }; description?: string; criticality?: string; maintenance?: boolean };
  type RuntimeCandidate = { id: string; name: string; runtime: string; runtime_id: string; state: string; description?: string; sub_state?: string; unit_file_state?: string; restart_count?: number; started_at?: string; exit_code?: number; health?: string; image?: string; compose_project?: string; compose_service?: string; ports?: number[]; frp?: { role: 'client' | 'server'; proxy_type?: string; server_address?: string; server_port?: number; local_address?: string; local_port?: number; remote_port?: number; bind_address?: string; domains?: string[] }; observed_at: string };
  type Discovery = { host: string; collected_at: string; collector_status: string; collector_error?: string; services: RuntimeCandidate[]; service_details_truncated?: boolean; connections?: Array<{ protocol: string; remote_address?: string; remote_port?: number; state: string; count: number; processes?: string[] }>; network_truncated?: boolean };
  type Health = { service_id: string; probe_node: string; state: 'healthy' | 'down' | 'unknown'; checked_at: string; detail?: string };
  type Management = { source: string; destination: string; state: string; last_observation: string };
  type GraphData = { kind: 'host' | 'service' | 'external' | 'candidate' | 'server'; refID: string; name: string; subtitle?: string; status?: string; count?: number; collapsed?: boolean; toggle?: () => void; candidate?: RuntimeCandidate; observed?: RuntimeCandidate[]; observedAt?: string; detailsTruncated?: boolean };
  type GraphNode = Node<GraphData>;
  type ServerStatus = 'checking' | 'online' | 'stale' | 'unavailable';
  type GraphInput = { hosts: Host[]; enrolled: ClientNode[]; services: Service[]; connections: Connection[]; discoveries: Discovery[]; health: Health[]; management: Management[]; serverStatus: ServerStatus; query: string; statusFilter: 'all' | 'online' | 'unknown'; collapsedHosts: string[]; showDeclared: boolean; showObserved: boolean; showCandidates: boolean; relationshipFilter: string; mobileLayout: boolean };
  type Props = { hosts: Host[]; enrolled: ClientNode[]; services: Service[]; connections: Connection[]; discoveries: Discovery[]; health: Health[]; management: Management[]; serverStatus: ServerStatus; query: string; statusFilter: 'all' | 'online' | 'unknown'; visible: boolean; operationFiles: OperationFile[]; onSelectHost: (nodeID: string) => void; onEditService: () => void; onEnrollHost: () => void; onLoadCandidates: (enabled: boolean) => void; onOpenOperation: (path: string) => void };

  let props: Props = $props();
  const hosts = $derived(props.hosts);
  const enrolled = $derived(props.enrolled);
  const services = $derived(props.services);
  const connections = $derived(props.connections);
  const discoveries = $derived(props.discoveries);
  const health = $derived(props.health);
  const management = $derived(props.management);
  const serverStatus = $derived(props.serverStatus);
  const operationFiles = $derived(props.operationFiles);
  const query = $derived(props.query);
  const statusFilter = $derived(props.statusFilter);
  const visible = $derived(props.visible);
  const onSelectHost = $derived(props.onSelectHost);
  const onEditService = $derived(props.onEditService);
  const onEnrollHost = $derived(props.onEnrollHost);
  const onLoadCandidates = $derived(props.onLoadCandidates);
  const onOpenOperation = $derived(props.onOpenOperation);

  const nodeTypes = { infra: InfraNode };
  const storageKey = `homelabdock-topology-v1:${typeof location === 'undefined' ? 'server' : location.host}`;
  let nodes = $state.raw<GraphNode[]>([]);
  let edges = $state.raw<Edge[]>([]);
  let collapsedHosts = $state<string[]>([]);
  let showDeclared = $state(true);
  let showObserved = $state(true);
  let showCandidates = $state(false);
  let mobileLayout = $state(false);
  let relationshipFilter = $state('all');
  let selectedNodeID = $state('');
  let selectedEdgeID = $state('');
  let resetRevision = $state(0);
  const connectionTypes = $derived([...new Set(connections.map((connection) => connection.type))].sort());
  const selectedNode = $derived(nodes.find((node) => node.id === selectedNodeID));
  const selectedEdge = $derived(edges.find((edge) => edge.id === selectedEdgeID));
  const graph = $derived.by(() => buildGraph({ hosts, enrolled, services, connections, discoveries, health, management, serverStatus, query, statusFilter, collapsedHosts, showDeclared, showObserved, showCandidates, relationshipFilter, mobileLayout }));

  onMount(() => {
    const media = window.matchMedia('(max-width: 720px)');
    const update = () => mobileLayout = media.matches;
    update();
    media.addEventListener('change', update);
    return () => media.removeEventListener('change', update);
  });

  $effect(() => {
    const next = graph;
    untrack(() => applyGraph(next, !mobileLayout));
  });

  $effect(() => {
    if (mobileLayout) return;
    try {
      const saved = Object.fromEntries(nodes.filter((node) => !node.id.startsWith('candidate:')).map((node) => [node.id, node.position]));
      localStorage.setItem(storageKey, JSON.stringify(saved));
    } catch { /* Browser storage may be disabled or full. */ }
  });

  function applyGraph(built: { nodes: GraphNode[]; edges: Edge[] }, restore: boolean) {
    if (restore) {
      try {
        const saved = JSON.parse(localStorage.getItem(storageKey) ?? '{}') as Record<string, { x: number; y: number }>;
        built.nodes = built.nodes.map((node) => saved[node.id] ? { ...node, position: saved[node.id] } : node);
      } catch { /* Invalid saved layout falls back to the automatic layout. */ }
    }
    nodes = built.nodes;
    edges = built.edges;
    if (selectedNodeID && !nodes.some((node) => node.id === selectedNodeID)) selectedNodeID = '';
    if (selectedEdgeID && !edges.some((edge) => edge.id === selectedEdgeID)) selectedEdgeID = '';
  }

  function buildGraph({ hosts, enrolled, services, connections, discoveries, health, management, serverStatus, query, statusFilter, collapsedHosts, showDeclared, showObserved, showCandidates, relationshipFilter, mobileLayout }: GraphInput): { nodes: GraphNode[]; edges: Edge[] } {
    const text = query.trim().toLowerCase();
    const clientsByName = new Map(enrolled.map((node) => [node.name, node]));
    const discoveredByHost = new Map(discoveries.map((item) => [item.host, item]));
    const runtimeLinks = linkRuntimeCandidates(hosts, services, discoveries);
    const matches = (value: string | undefined) => !text || value?.toLowerCase().includes(text);
    const hostServices = (host: Host) => showDeclared ? services.filter((service) => service.host_id === host.id) : [];
    const declaredHosts = showDeclared ? hosts.filter((host) => {
      const ownServices = hostServices(host);
      const candidates = showObserved && showCandidates ? discoveredByHost.get(host.name)?.services ?? [] : [];
      const matchedService = ownServices.some((service) => matches(`${service.name} ${service.id} ${service.purpose ?? ''} ${service.type}`) || (runtimeLinks.byService.get(service.id) ?? []).some((candidate) => matches(`${candidate.name} ${candidate.runtime} ${candidate.image ?? ''}`))) || candidates.some((service) => matches(`${service.name} ${service.runtime} ${service.image ?? ''}`));
      return matches(`${host.name} ${host.hostname ?? ''} ${host.location ?? ''} ${host.id}`) || matchedService;
    }) : [];
    const byName = new Map(declaredHosts.map((host) => [host.name, host]));
    const extraClients = showObserved ? enrolled.filter((node) => !byName.has(node.name) && matches(`${node.name} ${node.id}`)) : [];
    const hostModels: Array<{ key: string; name: string; host?: Host; client?: ClientNode }> = [
      ...declaredHosts.map((host) => ({ key: `host:${host.id}`, name: host.name, host, client: clientsByName.get(host.name) })),
      ...extraClients.map((client) => ({ key: `node:${client.id}`, name: client.name, client })),
    ].filter(({ client }) => statusFilter === 'all' || statusFilter === 'online' && !!client?.connected || statusFilter === 'unknown' && !client?.connected);
    const hostNodes = new Map<string, string>();
    for (const model of hostModels) {
      if (model.host) hostNodes.set(model.host.id, model.key);
      if (model.client) hostNodes.set(model.client.id, model.key);
    }
    const serviceNodes = new Map(services.map((service) => [service.id, `service:${service.id}`]));
    const visibleExternal = showDeclared ? services.filter((service) => service.external && matches(`${service.name} ${service.id} ${service.purpose ?? ''} ${service.type}`)) : [];
    const graphNodes: GraphNode[] = [];
    const graphEdges: Edge[] = [];
    let candidateCount = 0;
    const columns = mobileLayout ? 1 : 3;
    const rowHeights = new Array(Math.ceil(hostModels.length / columns)).fill(210) as number[];
    const childServices = new Map<string, Array<{ service?: Service; candidate?: RuntimeCandidate; observed?: RuntimeCandidate[] }>>();
    for (const model of hostModels) {
      const items: Array<{ service?: Service; candidate?: RuntimeCandidate; observed?: RuntimeCandidate[] }> = [];
      if (showDeclared && model.host) {
        for (const service of services.filter((item) => item.host_id === model.host?.id)) {
          const observed = runtimeLinks.byService.get(service.id) ?? [];
          if (matches(`${service.name} ${service.id} ${service.purpose ?? ''} ${service.type}`) || observed.some((candidate) => matches(`${candidate.name} ${candidate.runtime} ${candidate.image ?? ''}`)) || matches(`${model.name} ${model.host.id}`)) items.push({ service, observed });
        }
      }
      if (showObserved && showCandidates && (model.host || model.client)) {
        const snapshot = discoveredByHost.get(model.name);
        for (const candidate of snapshot?.services ?? []) {
          if (candidateCount >= 100) break;
          candidateCount++;
          if (showDeclared && runtimeLinks.byCandidate.has(`${model.name}\0${candidate.id}`)) continue;
          if (matches(`${candidate.name} ${candidate.runtime} ${candidate.image ?? ''}`) || matches(`${model.name} ${model.host?.id ?? model.client?.id ?? ''}`)) {
            items.push({ candidate });
          }
        }
      }
      childServices.set(model.key, items);
      const row = Math.floor(hostModels.indexOf(model) / columns);
      rowHeights[row] = Math.max(rowHeights[row], 86 + items.length * 54);
    }
    const rowY: number[] = [];
    for (let i = 0, y = 28; i < rowHeights.length; i++) {
      rowY[i] = y;
      y += rowHeights[i] + 38;
    }
    const layoutNodeIDs = [...hostModels.map((model) => model.key), ...visibleExternal.map((service) => `service:${service.id}`)];
    const layoutRefs = new Map(hostNodes);
    for (const service of services) {
      if (service.external && visibleExternal.some((item) => item.id === service.id)) layoutRefs.set(service.id, `service:${service.id}`);
      else if (service.host_id && hostNodes.has(service.host_id)) layoutRefs.set(service.id, hostNodes.get(service.host_id)!);
    }
    const layoutLinks: Array<[string, string]> = [];
    if (showDeclared) {
      for (const connection of connections) {
        const source = layoutRefs.get(connection.source), target = layoutRefs.get(connection.destination);
        if (source && target && source !== target) layoutLinks.push([source, target]);
      }
      for (const service of services) {
        const dependent = layoutRefs.get(service.id);
        if (!dependent) continue;
        for (const dependency of service.depends_on ?? []) {
          const upstream = layoutRefs.get(dependency);
          if (upstream && upstream !== dependent) layoutLinks.push([upstream, dependent]);
        }
      }
    }
    const ranks = dependencyLayers(layoutNodeIDs, layoutLinks);
    const layered = layoutLinks.length > 0;
    const hostPositions = new Map<string, { x: number; y: number }>();
    const externalPositions = new Map<string, { x: number; y: number }>();
    if (layered && mobileLayout) {
      let y = 128;
      for (const model of hostModels) {
        const collapsed = collapsedHosts.includes(model.key);
        const itemCount = collapsed ? 0 : childServices.get(model.key)?.length ?? 0;
        hostPositions.set(model.key, { x: 26, y });
        y += (collapsed ? 58 : Math.max(82, 80 + itemCount * 54)) + 38;
      }
      for (const service of visibleExternal) {
        externalPositions.set(service.id, { x: 26, y });
        y += 92;
      }
    } else if (layered) {
      const byLayer = new Map<number, string[]>();
      for (const id of layoutNodeIDs) {
        const rank = ranks.get(id) ?? 0;
        byLayer.set(rank, [...(byLayer.get(rank) ?? []), id]);
      }
      for (const [rank, ids] of byLayer) {
        let y = 28;
        for (const id of ids) {
          const model = hostModels.find((item) => item.key === id);
          const external = visibleExternal.find((service) => `service:${service.id}` === id);
          const position = { x: 340 + rank * 360, y };
          if (model) {
            hostPositions.set(id, position);
            const collapsed = collapsedHosts.includes(id);
            const itemCount = collapsed ? 0 : childServices.get(id)?.length ?? 0;
            y += (collapsed ? 58 : Math.max(82, 80 + itemCount * 54)) + 38;
          } else if (external) {
            externalPositions.set(external.id, position);
            y += 54 + 38;
          }
        }
      }
    } else {
      for (const [index, model] of hostModels.entries()) {
        const row = Math.floor(index / columns);
        hostPositions.set(model.key, { x: mobileLayout ? 26 : 340 + (index % columns) * 340, y: mobileLayout ? 128 + rowY[row] - 28 : rowY[row] });
      }
      const mobileExternalY = 128 + (rowY.at(-1) ?? 28) - 28 + (rowHeights.at(-1) ?? 0) + 38;
      for (const [index, service] of visibleExternal.entries()) externalPositions.set(service.id, mobileLayout ? { x: 26, y: mobileExternalY + index * 92 } : { x: 1400, y: 28 + index * 88 });
    }
    for (const model of hostModels) {
      const items = childServices.get(model.key) ?? [];
      const collapsed = collapsedHosts.includes(model.key);
      const visibleItems = collapsed ? [] : items;
      const hostStatus = displayState(!!model.host?.maintenance, model.client ? nodeState(model.client) : 'unknown');
      graphNodes.push({ id: model.key, type: 'infra', position: hostPositions.get(model.key) ?? { x: 340, y: 28 }, width: 292, height: collapsed ? 58 : Math.max(82, 80 + visibleItems.length * 54), zIndex: 0, data: { kind: 'host', refID: model.host?.id ?? model.client?.id ?? model.key, name: model.name, subtitle: `${model.host?.location || model.host?.hostname || (model.host ? 'Declared host' : 'Discovered Client')}`, status: hostStatus, count: items.length, collapsed, toggle: () => toggleHost(model.key) } });
      for (const [serviceIndex, item] of visibleItems.entries()) {
        if (item.service) {
          const service = item.service;
          graphNodes.push({ id: `service:${service.id}`, type: 'infra', parentId: model.key, extent: 'parent', position: { x: 15, y: 55 + serviceIndex * 54 }, width: 260, height: 46, data: { kind: 'service', refID: service.id, name: service.name, subtitle: `${service.type}${service.runtime ? ` · ${service.runtime}` : ''}`, status: displayState(!!service.maintenance, serviceHealth(service, health)), observed: item.observed } });
        } else if (item.candidate) {
          const candidate = item.candidate;
          const stale = isStale(discoveredByHost.get(model.name)?.collected_at);
          graphNodes.push({ id: `candidate:${model.key}:${candidate.id}`, type: 'infra', parentId: model.key, extent: 'parent', position: { x: 15, y: 55 + serviceIndex * 54 }, width: 260, height: 46, data: { kind: 'candidate', refID: candidate.id, name: candidate.name, subtitle: `${candidate.compose_project ? `${candidate.compose_project}/` : ''}${candidate.compose_service || candidate.image || candidate.runtime}`, status: stale ? 'stale' : candidate.health || candidate.state, candidate, observedAt: discoveredByHost.get(model.name)?.collected_at, detailsTruncated: discoveredByHost.get(model.name)?.service_details_truncated } });
        }
      }
    }
    for (const service of visibleExternal) {
      graphNodes.push({ id: `service:${service.id}`, type: 'infra', position: externalPositions.get(service.id) ?? { x: 1400, y: 28 }, width: 270, height: 54, data: { kind: 'external', refID: service.id, name: service.name, subtitle: `External · ${service.type}`, status: displayState(!!service.maintenance, serviceHealth(service, health)) } });
    }
    graphNodes.unshift({ id: 'server:homelabdock', type: 'infra', position: { x: 26, y: 28 }, width: 260, height: 58, data: { kind: 'server', refID: 'homelabdock-server', name: 'HomeLabDock Server', subtitle: 'Control plane', status: serverStatus === 'unavailable' ? 'offline' : serverStatus === 'checking' ? 'unknown' : serverStatus } });
    const refNode = (id: string) => hostNodes.get(id) ?? serviceNodes.get(id);
    if (showDeclared) {
      const edgeKeys = new Set<string>();
      for (const connection of connections) {
        if (relationshipFilter !== 'all' && relationshipFilter !== connection.type) continue;
        const source = refNode(connection.source), target = refNode(connection.destination);
        if (!source || !target || source === target) continue;
        const key = `${source}\x00${target}`;
        edgeKeys.add(key);
        const state = displayState(!!connection.maintenance, connectionHealthState(connection));
        const color = state === 'healthy' ? '--color-success' : state === 'down' ? '--color-error' : state === 'degraded' || state === 'stale' ? '--color-warning' : state === 'unknown' ? '--color-info' : '--color-secondary';
        graphEdges.push({ id: `declared:${connection.id}`, source, target, type: 'smoothstep', label: `${connection.type.replaceAll('_', ' ')}${state ? ` · ${prettyState(state)}` : ''}`, animated: false, style: `stroke: var(${color}); stroke-width: 1.6${state === 'stale' || state === 'unknown' ? '; stroke-dasharray: 5 4' : ''}`, data: { kind: 'declared', refID: connection.id } });
      }
      for (const service of services) {
        for (const dependency of service.depends_on ?? []) {
          if (relationshipFilter !== 'all' && relationshipFilter !== 'service_dependency') continue;
          const source = refNode(service.id), target = refNode(dependency);
          const key = `${source}\x00${target}`;
          if (!source || !target || source === target || edgeKeys.has(key)) continue;
          graphEdges.push({ id: `depends:${service.id}:${dependency}`, source, target, type: 'smoothstep', label: 'depends on', style: 'stroke: var(--color-secondary); stroke-width: 1.4; stroke-dasharray: 5 4', data: { kind: 'dependency', source: service.id, target: dependency } });
        }
      }
    }
    if (showObserved && (relationshipFilter === 'all' || relationshipFilter === 'management')) {
      for (const link of management) {
        const client = enrolled.find((node) => node.name === link.source);
        const host = hosts.find((item) => item.name === link.source);
        const target = host ? hostNodes.get(host.id) : client ? hostNodes.get(client.id) : undefined;
        if (!target) continue;
        const online = link.state === 'connected' || link.state === 'online';
        const label = online ? 'online' : link.state === 'stale' ? 'stale' : 'unknown';
        graphEdges.push({ id: `management:${client?.id ?? link.source}`, source: 'server:homelabdock', target, type: 'smoothstep', label: `Client · ${label}`, style: online ? 'stroke: var(--color-success); stroke-width: 2' : 'stroke: var(--color-warning); stroke-width: 1.5; stroke-dasharray: 5 4', data: { kind: 'management', refID: client?.id ?? link.source, source: link.source, destination: link.destination, state: link.state, lastObservation: link.last_observation } });
      }
    }
    if (showObserved && showCandidates && showDeclared && (relationshipFilter === 'all' || relationshipFilter === 'observed_network')) {
      for (const link of observedServiceLinks(hosts, services, enrolled, discoveries)) {
        const source = link.sourceServiceID ? serviceNodes.get(link.sourceServiceID) : hostNodes.get(link.sourceHostID), target = serviceNodes.get(link.serviceID);
        if (!source || !target) continue;
        graphEdges.push({ id: `observed-network:${link.sourceServiceID ?? link.sourceHostID}:${link.serviceID}:${link.port}`, source, target, type: 'smoothstep', label: `TCP ${link.port} · ${link.count}`, style: 'stroke: var(--color-warning); stroke-width: 1.6; stroke-dasharray: 3 4', data: { kind: 'observed_network', sourceName: link.sourceName, sourceServiceID: link.sourceServiceID, processName: link.processName, serviceID: link.serviceID, protocol: link.protocol, port: link.port, count: link.count, observedAt: link.observedAt } });
      }
    }
    if (showObserved && showCandidates && showDeclared && (relationshipFilter === 'all' || relationshipFilter === 'frp_config')) {
      for (const link of frpConfiguredLinks(hosts, enrolled, discoveries)) {
        const sourceHost = hosts.find((host) => host.name === link.sourceHost);
        const sourceClient = enrolled.find((client) => client.id === link.sourceHostID);
        const sourceKey = sourceHost ? `host:${sourceHost.id}` : sourceClient ? `node:${sourceClient.id}` : '';
        const source = sourceKey ? `candidate:${sourceKey}:${link.candidateID}` : '';
        const target = hostNodes.get(link.targetHostID);
        if (!source || !target) continue;
        graphEdges.push({ id: `frp-config:${link.sourceHostID}:${link.candidateID}`, source, target, type: 'smoothstep', label: `FRP config · ${link.remotePort || 'mapped'}`, style: 'stroke: var(--color-warning); stroke-width: 1.6; stroke-dasharray: 5 4', data: { kind: 'frp_config', sourceName: link.sourceHost, targetHostID: link.targetHostID, candidateID: link.candidateID, serverAddress: link.serverAddress, serverPort: link.serverPort, remotePort: link.remotePort, localAddress: link.localAddress, localPort: link.localPort, observedAt: link.observedAt } });
      }
    }
    const visibleNodes = new Set(graphNodes.map((node) => node.id));
    return { nodes: graphNodes, edges: graphEdges.filter((edge) => visibleNodes.has(edge.source) && visibleNodes.has(edge.target)) };
  }

  function serviceHealth(service: Service, checks: Health[]) {
    const probeNames = healthProbeNames(service, hosts);
    const results = checks.filter((item) => item.service_id === service.id && probeNames.includes(item.probe_node));
    return healthState(results, !!service.health_check);
  }

  function connectionHealthResults(connection: Connection) {
    if (!connection.health_check) return [];
    const probeNames = connectionHealthProbeNames(connection, hosts, services);
    return health.filter((item) => item.service_id === connection.id && probeNames.includes(item.probe_node));
  }

  function connectionHealthState(connection: Connection) {
    return healthState(connectionHealthResults(connection), !!connection.health_check);
  }

  function toggleHost(id: string) {
    collapsedHosts = collapsedHosts.includes(id) ? collapsedHosts.filter((item) => item !== id) : [...collapsedHosts, id];
  }

  function selectNode(event: { node: GraphNode }) {
    selectedNodeID = event.node.id;
    selectedEdgeID = '';
  }

  function selectEdge(event: { edge: Edge }) {
    selectedEdgeID = event.edge.id;
    selectedNodeID = '';
  }

  function resetLayout() {
    try { localStorage.removeItem(storageKey); } catch { /* Browser storage may be disabled. */ }
    applyGraph(graph, false);
    resetRevision++;
  }

  function prettyState(state: string) {
    return state ? state.replaceAll('_', ' ') : 'Unknown';
  }

  function parsedDate(value?: string | null) {
    const timestamp = value ? Date.parse(value) : Number.NaN;
    return Number.isFinite(timestamp) && timestamp > 0 ? new Date(timestamp) : null;
  }

  function formatDate(value?: string | null, dateOnly = false) {
    const date = parsedDate(value);
    return date ? date.toLocaleString([], dateOnly ? { dateStyle: 'medium' } : undefined) : 'Not observed';
  }

  function isStale(value?: string | null, maxAge = 180_000) {
    const date = parsedDate(value);
    return !date || Date.now() - date.getTime() > maxAge;
  }
</script>

<section class="topology-panel flow-panel" aria-label="Infrastructure topology graph">
  <div class="topology-heading"><div><h2>Infrastructure topology</h2><p>{hosts.length} declared hosts · {services.filter((service) => !service.external).length} hosted services · {connections.length} relationships · {enrolled.length} Clients</p></div><button class="text-button" type="button" onclick={onEditService}>Edit inventory</button></div>
  <div class="flow-toolbar" role="group" aria-label="Topology filters">
    <label><input type="checkbox" bind:checked={showDeclared} /> Declared</label>
    <label><input type="checkbox" bind:checked={showObserved} /> Observed</label>
    <label><input type="checkbox" checked={showCandidates} disabled={!showObserved} onchange={(event) => { showCandidates = event.currentTarget.checked; onLoadCandidates(showCandidates); }} /> Runtime discovery</label>
    <label class="relationship-select">Connections<select bind:value={relationshipFilter}><option value="all">All types</option><option value="management">Management</option><option value="observed_network">Observed network</option><option value="frp_config">FRP configuration</option>{#each connectionTypes as type}<option value={type}>{type.replaceAll('_', ' ')}</option>{/each}</select></label>
    <button type="button" class="text-button" onclick={resetLayout}>Reset layout</button>
  </div>
  {#if showObserved && showCandidates}
    {#if discoveries.length === 0}<p class="candidate-status" role="status">No runtime discovery snapshots are available yet.</p>{/if}
    {#each discoveries.filter((item) => item.collector_status !== 'ok' || isStale(item.collected_at)) as item (item.host)}
      <p class="candidate-status" role="status">{item.host}: {item.collector_status === 'disabled' ? 'Runtime collectors disabled' : item.collector_status !== 'ok' ? `Collector error: ${item.collector_error || 'unavailable'}` : `Observation stale · ${formatDate(item.collected_at)}`}</p>
    {/each}
  {/if}
  {#if hosts.length === 0 && enrolled.length === 0 && services.length === 0}
    <div class="topology-empty">
      <h3>No infrastructure mapped yet</h3>
      <p>Enroll a Client to see its host, then add declared services and relationships as you map the lab.</p>
      <button class="primary-button" type="button" onclick={onEnrollHost}>Enroll a Client</button>
    </div>
  {:else}<div class="flow-canvas">
    <SvelteFlow bind:nodes bind:edges {nodeTypes} onnodeclick={selectNode} onedgeclick={selectEdge} fitView fitViewOptions={{ padding: '18%' }} minZoom={0.12} maxZoom={2} deleteKey={null} ariaLabelConfig={{ 'node.a11yDescription.default': 'Press Enter or Space to select this infrastructure item. Press Escape to clear selection.', 'node.a11yDescription.keyboardDisabled': 'This infrastructure item is not keyboard movable.', 'edge.a11yDescription.default': 'Press Enter or Space to inspect this infrastructure connection. Press Escape to clear selection.', 'controls.ariaLabel': 'Topology controls', 'controls.zoomIn.ariaLabel': 'Zoom in on topology', 'controls.zoomOut.ariaLabel': 'Zoom out on topology', 'controls.fitView.ariaLabel': 'Fit topology to view', 'controls.interactive.ariaLabel': 'Toggle topology interactivity', 'minimap.ariaLabel': 'Topology overview map', 'handle.ariaLabel': 'Topology connection handle' }}>
      <Background variant={BackgroundVariant.Dots} gap={20} size={1} />
      <Controls />
      <MiniMap ariaLabel="Infrastructure topology overview map" pannable zoomable />
      <FlowReset resetRevision={resetRevision} {visible} {mobileLayout} />
    </SvelteFlow>
    {#if selectedNode || selectedEdge}
      <aside class="flow-inspector" aria-label="Selected topology detail">
        <button class="inspector-close" aria-label="Close details" type="button" onclick={() => { selectedNodeID = ''; selectedEdgeID = ''; }}>×</button>
        {#if selectedNode}
          {@const data = selectedNode.data}
          <span class="flow-kicker">{data.kind === 'candidate' ? 'DISCOVERED CANDIDATE' : data.kind.toUpperCase()}</span>
          <h3>{data.name}</h3>
          {#if data.kind === 'host'}
            {@const host = hosts.find((item) => item.id === data.refID)}
            {@const client = enrolled.find((item) => item.name === (host?.name ?? data.name))}
            {#if host}<p>{host.description || host.location || host.hostname || host.id}</p><dl><div><dt>Declared state</dt><dd>{host.maintenance ? 'Maintenance' : 'Normal'}</dd></div>{#if host.ssh_user}<div><dt>SSH user</dt><dd>{host.ssh_user}</dd></div>{/if}<div><dt>Addresses</dt><dd>{host.addresses?.join(', ') || 'Not declared'}</dd></div><div><dt>Access routes</dt><dd>{host.access_routes?.join(', ') || 'Not declared'}</dd></div></dl>{/if}
            <dl><div><dt>Management</dt><dd>{client?.connected ? 'Connected' : client ? 'Unknown' : 'No enrolled Client'}</dd></div>{#if client}<div><dt>Last seen</dt><dd>{formatDate(client.last_seen)}</dd></div><div><dt>SSH</dt><dd>{client.name}</dd></div>{/if}</dl>
            {#if client}<button class="text-button" type="button" onclick={() => { onSelectHost(client.id); selectedNodeID = ''; }}>Open host details</button>{/if}
          {:else if data.kind === 'candidate' && data.candidate}
            <p>{data.candidate.state}{data.candidate.health ? ` · ${data.candidate.health}` : ''}</p>
            {#if data.candidate.frp}
              {@const frp = data.candidate.frp}
              <dl><div><dt>Evidence</dt><dd>FRP configuration · {frp.role}</dd></div>{#if frp.role === 'client'}<div><dt>Proxy name</dt><dd>{data.candidate.runtime_id}</dd></div><div><dt>Proxy type</dt><dd>{frp.proxy_type}</dd></div><div><dt>FRP server</dt><dd>{frp.server_address}:{frp.server_port}</dd></div><div><dt>Local service</dt><dd>{frp.local_address}:{frp.local_port || 'plugin'}</dd></div><div><dt>Server port</dt><dd>{frp.remote_port || 'Assigned by FRP'}</dd></div>{#if frp.domains?.length}<div><dt>Domains</dt><dd>{frp.domains.join(', ')}</dd></div>{/if}{:else}<div><dt>Bind address</dt><dd>{frp.bind_address || 'Default'}</dd></div>{/if}<div><dt>Observed</dt><dd>{data.observedAt ? formatDate(data.observedAt) : 'Unknown'}</dd></div></dl>
              <p class="inspector-note">This describes configured forwarding only; it does not verify an active tunnel or reachable endpoint.</p>
            {:else}
              <dl>{#if data.candidate.runtime === 'systemd'}<div><dt>Description</dt><dd>{data.candidate.description || 'Not provided'}</dd></div><div><dt>Substate</dt><dd>{data.candidate.sub_state || 'Not reported'}</dd></div><div><dt>Unit file</dt><dd>{data.candidate.unit_file_state || 'Not reported'}</dd></div><div><dt>Restarts</dt><dd>{data.candidate.restart_count ?? 'Not reported'}</dd></div>{:else if data.candidate.runtime === 'pm2'}<div><dt>Restarts</dt><dd>{data.candidate.restart_count ?? 'Not reported'}</dd></div><div><dt>Started</dt><dd>{data.candidate.started_at ? formatDate(data.candidate.started_at) : 'Not reported'}</dd></div><div><dt>Namespace</dt><dd>{data.candidate.runtime_id.split('/')[0] || 'default'}</dd></div>{:else if data.candidate.runtime === 'process'}<div><dt>Process name selector</dt><dd>{data.candidate.runtime_id}</dd></div><div><dt>Started</dt><dd>{data.candidate.started_at ? formatDate(data.candidate.started_at) : 'Not reported'}</dd></div><div><dt>Resource sample</dt><dd>CPU and aggregate RSS; no memory limit configured</dd></div>{:else}<div><dt>Compose</dt><dd>{data.candidate.compose_project ? `${data.candidate.compose_project}/${data.candidate.compose_service}` : 'Not labelled'}</dd></div><div><dt>Image</dt><dd>{data.candidate.image || 'Unknown'}</dd></div><div><dt>Ports</dt><dd>{data.candidate.ports?.join(', ') || 'None reported'}</dd></div><div><dt>Restarts</dt><dd>{data.candidate.restart_count ?? 'Not reported'}</dd></div><div><dt>Started</dt><dd>{data.candidate.started_at ? formatDate(data.candidate.started_at) : 'Not reported'}</dd></div>{#if data.candidate.exit_code != null}<div><dt>Exit code</dt><dd>{data.candidate.exit_code}</dd></div>{/if}{/if}<div><dt>Observed</dt><dd>{data.observedAt ? formatDate(data.observedAt) : 'Unknown'}</dd></div></dl>
              {#if data.detailsTruncated}<p class="inspector-note">Docker lifecycle metadata is sampled in rotating batches; missing fields may be collected on a later cycle.</p>{/if}
              <p class="inspector-note">Candidate observations do not change declared inventory.</p>
            {/if}
          {:else if data.kind === 'service' || data.kind === 'external'}
            {@const service = services.find((item) => item.id === data.refID)}
            {#if service}
              {@const probeNames = healthProbeNames(service, hosts)}
              {#if service.description}<p>{service.description}</p>{:else if service.purpose}<p>{service.purpose}</p>{/if}
              <dl>
                <div><dt>Service ID</dt><dd>{service.id}</dd></div>
                <div><dt>Type</dt><dd>{service.type}</dd></div>
                <div><dt>Host</dt><dd>{service.external ? 'External' : service.host_id || 'Not declared'}</dd></div>
                {#if service.purpose}<div><dt>Purpose</dt><dd>{service.purpose}</dd></div>{/if}
                <div><dt>Runtime</dt><dd>{service.runtime || 'Not declared'}{service.runtime_id ? ` · ${service.runtime_id}` : ''}</dd></div>
                {#if data.observed?.length}
                  <div><dt>Matched runtime</dt><dd>{data.observed.map((item) => `${item.runtime_id} · ${item.state}${item.health ? ` · ${item.health}` : ''}`).join('; ')}</dd></div>
                  <div><dt>Deployed image</dt><dd>{[...new Set(data.observed.map((item) => item.image).filter(Boolean))].join(', ') || 'Not reported'}</dd></div>
                  <div><dt>Runtime observation</dt><dd>{data.observed.map((item) => formatDate(item.observed_at)).join('; ')}</dd></div>
                {/if}
                <div><dt>Criticality</dt><dd>{service.criticality || 'Not declared'}</dd></div>
                <div><dt>Tags</dt><dd>{service.tags?.join(', ') || 'Not declared'}</dd></div>
                <div><dt>Endpoints</dt><dd>{service.endpoints?.join(', ') || 'Not declared'}</dd></div>
                <div><dt>Ports</dt><dd>{service.ports?.join(', ') || 'Not declared'}</dd></div>
                <div><dt>Configuration</dt><dd>{service.config_files?.join(', ') || 'Not declared'}</dd></div>
                {#if service.health_check}<div><dt>Health check</dt><dd>{service.health_check.type} · {service.health_check.target || 'Custom command'}</dd></div><div><dt>Probe hosts</dt><dd>{probeNames.join(', ') || 'None configured'}</dd></div><div><dt>Timeout</dt><dd>{service.health_check.timeout_seconds ? `${service.health_check.timeout_seconds}s` : '5s default'}</dd></div>{/if}
                <div><dt>Dependencies</dt><dd>{service.depends_on?.join(', ') || 'None declared'}</dd></div>
                <div><dt>Declared state</dt><dd>{service.maintenance ? 'Maintenance' : 'Normal'}</dd></div>
                <div><dt>Observed health checks</dt><dd>{prettyState(serviceHealth(service, health))}</dd></div>
                {#each health.filter((item) => item.service_id === service.id) as result (`${result.service_id}-${result.probe_node}`)}<div><dt>{result.probe_node}</dt><dd>{prettyState(result.state)} · {formatDate(result.checked_at)}</dd></div>{/each}
              </dl>
              <button class="text-button" type="button" onclick={onEditService}>Edit service inventory</button>
              {@const serviceHost = hosts.find((item) => item.id === service.host_id)}
              {@const serviceKnowledge = relatedOperationalKnowledge(operationFiles, [service.id, service.name, service.runtime_id, serviceHost?.id, serviceHost?.name, serviceHost?.hostname])}
              {#if serviceKnowledge.length}<section class="related-issues" aria-label="Related operational knowledge"><h4>Operational knowledge</h4><ul>{#each serviceKnowledge as document (document.path)}<li><button type="button" onclick={() => onOpenOperation(document.path)}><span><small>{document.path.split('/')[0]}</small>{document.path.split('/').at(-1)?.replace(/\.md$/, '')}</span><time datetime={document.updated_at}>Updated {formatDate(document.updated_at, true)}</time></button></li>{/each}</ul></section>{/if}
            {/if}
          {:else}
            <p>{data.subtitle}</p>
          {/if}
        {:else if selectedEdge}
          {@const detail = selectedEdge.data as { kind?: string; refID?: string; source?: string; destination?: string; state?: string; lastObservation?: string; sourceName?: string; sourceServiceID?: string; processName?: string; serviceID?: string; protocol?: string; port?: number; count?: number; observedAt?: string; targetHostID?: string; candidateID?: string; serverAddress?: string; serverPort?: number; remotePort?: number; localAddress?: string; localPort?: number }}
          <span class="flow-kicker">{detail.kind === 'management' ? 'OBSERVED MANAGEMENT LINK' : detail.kind === 'observed_network' ? 'UNVERIFIED OBSERVED NETWORK' : detail.kind === 'frp_config' ? 'FRP CONFIGURATION MATCH' : 'DECLARED RELATIONSHIP'}</span>
          <h3>{detail.kind === 'management' ? `${detail.source} → ${detail.destination}` : detail.kind === 'observed_network' ? `${detail.sourceServiceID ? services.find((item) => item.id === detail.sourceServiceID)?.name || detail.sourceServiceID : detail.sourceName} → ${services.find((item) => item.id === detail.serviceID)?.name || detail.serviceID}` : detail.kind === 'frp_config' ? `${detail.sourceName} → ${hosts.find((item) => item.id === detail.targetHostID)?.name || detail.targetHostID}` : connections.find((item) => item.id === detail.refID)?.type.replaceAll('_', ' ') || 'Service dependency'}</h3>
          {#if detail.kind === 'management'}<dl><div><dt>State</dt><dd>{prettyState(detail.state || '')}</dd></div><div><dt>Last observation</dt><dd>{detail.lastObservation ? formatDate(detail.lastObservation) : 'Unknown'}</dd></div></dl>
          {:else if detail.kind === 'observed_network'}<dl><div><dt>Evidence</dt><dd>Fresh established TCP socket matched to an explicit host IP and unique declared port</dd></div>{#if detail.processName}<div><dt>Source process</dt><dd>{detail.processName} · exact declared runtime ID</dd></div>{/if}<div><dt>Protocol / port</dt><dd>{detail.protocol?.toUpperCase()} {detail.port}</dd></div><div><dt>Socket count</dt><dd>{detail.count}</dd></div><div><dt>Observed</dt><dd>{detail.observedAt ? formatDate(detail.observedAt) : 'Unknown'}</dd></div></dl><p class="inspector-note">This live observation is not verified as a durable dependency and is never saved to inventory.</p>
          {:else if detail.kind === 'frp_config'}<dl><div><dt>Evidence</dt><dd>FRP client config server address uniquely matches a declared host</dd></div><div><dt>Configured endpoint</dt><dd>{detail.serverAddress}:{detail.serverPort || 'default'}</dd></div><div><dt>Forwarded port</dt><dd>{detail.remotePort || 'Assigned by FRP'} → {detail.localAddress || '127.0.0.1'}:{detail.localPort || 'plugin'}</dd></div><div><dt>Configuration read</dt><dd>{detail.observedAt ? formatDate(detail.observedAt) : 'Unknown'}</dd></div></dl><p class="inspector-note">This is configuration evidence only. The FRP server, active tunnel, and forwarded endpoint health are unknown.</p>
          {:else}{@const connection = connections.find((item) => item.id === detail.refID)}{#if connection}{@const connectionResults = connectionHealthResults(connection)}{@const probeNames = connection.health_check ? connectionHealthProbeNames(connection, hosts, services) : []}{@const lastVerified = connectionResults.reduce((latest, item) => !latest || Date.parse(item.checked_at) > Date.parse(latest) ? item.checked_at : latest, '')}<dl><div><dt>Connection ID</dt><dd>{connection.id}</dd></div><div><dt>Source</dt><dd>{services.find((item) => item.id === connection.source)?.name || hosts.find((item) => item.id === connection.source)?.name || connection.source}</dd></div><div><dt>Destination</dt><dd>{services.find((item) => item.id === connection.destination)?.name || hosts.find((item) => item.id === connection.destination)?.name || connection.destination}</dd></div><div><dt>Direction</dt><dd>{connection.direction || 'Not declared'}</dd></div><div><dt>Protocol / ports</dt><dd>{connection.protocol || 'Not declared'} · {connection.source_port || '—'} → {connection.destination_port || '—'}</dd></div><div><dt>Logical dependency</dt><dd>{connection.logical_dependency ? 'Yes' : 'No'}</dd></div><div><dt>Underlying transport</dt><dd>{connection.underlying_transport || 'Not declared'}</dd></div><div><dt>Intermediary links</dt><dd>{connection.intermediary_connections?.join(', ') || 'None declared'}</dd></div><div><dt>Criticality</dt><dd>{connection.criticality || 'Not declared'}</dd></div><div><dt>Declared state</dt><dd>{connection.maintenance ? 'Maintenance' : 'Normal'}</dd></div><div><dt>Description</dt><dd>{connection.description || 'Not declared'}</dd></div>{#if connection.health_check}<div><dt>Health check</dt><dd>{connection.health_check.type} · {connection.health_check.target || 'Custom command'}</dd></div><div><dt>Probe hosts</dt><dd>{probeNames.join(', ') || 'None configured'}</dd></div><div><dt>Timeout</dt><dd>{connection.health_check.timeout_seconds ? `${connection.health_check.timeout_seconds}s` : '5s default'}</dd></div><div><dt>Health</dt><dd>{prettyState(connectionHealthState(connection))}</dd></div><div><dt>Last verified</dt><dd>{lastVerified ? formatDate(lastVerified) : 'Never'}</dd></div>{#each connectionResults as result (`${result.service_id}-${result.probe_node}`)}<div><dt>{result.probe_node}</dt><dd>{prettyState(result.state)} · {formatDate(result.checked_at)}{result.detail ? ` · ${result.detail}` : ''}</dd></div>{/each}{:else}<div><dt>Health</dt><dd>Not monitored</dd></div>{/if}</dl>{:else}<p>Declared dependency in service inventory.</p>{/if}{/if}
        {/if}
      </aside>
    {/if}
  {#if showObserved && showCandidates}<div class="candidate-limit">Candidates are capped at 100; observed TCP paths at 256.</div>{/if}
  </div>{/if}
  <div class="flow-legend"><span><i class="legend-declared"></i>Declared relationship</span><span><i class="legend-management"></i>Observed management tunnel</span><span><i class="legend-observed-network"></i>Unverified observed TCP path</span><span><i class="legend-candidate"></i>Unverified runtime candidate</span><small>FRP config matches are dashed and do not imply tunnel health. Drag nodes to arrange; pan, zoom, fit, and minimap controls are available. Layout is saved in this browser.</small></div>
</section>

<style>
  .flow-toolbar { display: flex; flex-wrap: wrap; align-items: center; gap: 9px 16px; min-height: 48px; padding: 8px 12px; border-bottom: 1px solid var(--line); background: var(--surface); }
  .flow-toolbar label { display: inline-flex; align-items: center; gap: 6px; min-height: 32px; color: var(--muted); font-size: .8125rem; cursor: pointer; }
  .flow-toolbar label input { width: 16px; height: 16px; accent-color: var(--color-primary); }
  .relationship-select { margin-left: auto; }
  .relationship-select select { min-height: 34px; max-width: 170px; padding: 0 8px; border: 1px solid var(--line); border-radius: 5px; color: var(--text); background: var(--surface-raised); font-size: .8125rem; }
  .flow-toolbar .text-button { font-size: .8125rem; }
  .candidate-status { margin: 0; padding: 6px 12px; border-bottom: 1px solid var(--line); color: var(--muted); background: var(--surface); font-size: .75rem; overflow-wrap: anywhere; }
  .flow-canvas { position: relative; height: min(68vh, 760px); min-height: 480px; overflow: hidden; border-bottom: 1px solid var(--line); background: var(--surface-raised); }
  .flow-canvas :global(.svelte-flow) { --xy-node-background-color: var(--surface); --xy-node-color: var(--text); --xy-edge-stroke: var(--line-strong); --xy-controls-button-background-color: var(--surface); --xy-controls-button-color: var(--text); --xy-controls-button-border-color: var(--line); --xy-minimap-background-color: var(--surface); --xy-minimap-mask-background-color: color-mix(in srgb, var(--color-base-300) 65%, transparent); --xy-minimap-node-background-color: var(--color-secondary); }
  .flow-canvas :global(.svelte-flow__edge-text) { fill: var(--muted); font: 12px var(--font-mono); }
  .flow-canvas :global(.svelte-flow__edge-textbg) { fill: var(--surface); }
  .flow-canvas :global(.svelte-flow__minimap) { border: 1px solid var(--line); border-radius: 5px; }
  .flow-inspector { position: absolute; z-index: 5; top: 12px; right: 12px; width: min(300px,calc(100% - 24px)); max-height: calc(100% - 24px); overflow: auto; padding: 15px; border: 1px solid var(--line-strong); border-radius: 8px; background: var(--surface); box-shadow: var(--shadow); }
  .inspector-close { position: absolute; top: 6px; right: 8px; padding: 0 4px; border: 0; color: var(--muted); background: transparent; cursor: pointer; font-size: 18px; }
  .flow-kicker { color: var(--muted); font: 600 .75rem var(--font-mono); }
  .flow-inspector h3 { margin: 6px 22px 7px 0; font-size: 1rem; overflow-wrap: anywhere; }
  .flow-inspector p { margin: 5px 0 10px; color: var(--muted); font-size: .8125rem; line-height: 1.5; overflow-wrap: anywhere; }
  .flow-inspector dl { display: grid; gap: 0; margin: 9px 0; }
  .flow-inspector dl div { display: flex; justify-content: space-between; gap: 10px; padding: 6px 0; border-top: 1px solid var(--line); }
  .flow-inspector dt { color: var(--muted); font-size: .75rem; }
  .flow-inspector dd { max-width: 68%; margin: 0; color: var(--text); font: .75rem/1.45 var(--font-mono); text-align: right; overflow-wrap: anywhere; }
  .flow-inspector .text-button { margin-top: 4px; font-size: .8125rem; }
  .inspector-note { padding: 8px; border-radius: 5px; background: var(--surface-raised); }
  .candidate-limit { position: absolute; bottom: 12px; left: 12px; padding: 5px 8px; border: 1px solid var(--line); border-radius: 5px; color: var(--muted); background: var(--surface); font-size: .75rem; }
  .flow-legend { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 16px; min-height: 40px; padding: 8px 12px; color: var(--muted); font-size: .75rem; }
  .flow-legend span { display: inline-flex; align-items: center; gap: 5px; }
  .flow-legend i { width: 16px; border-top: 2px solid var(--color-secondary); }
  .flow-legend .legend-management { border-color: var(--color-success); }
  .flow-legend .legend-observed-network { border-top-style: dashed; border-color: var(--color-warning); }
  .flow-legend .legend-candidate { border-top-style: dashed; border-color: var(--muted); }
  .flow-legend small { margin-left: auto; font-size: inherit; }
  @media (max-width: 720px) { .flow-toolbar { gap: 7px 10px; }.relationship-select { margin-left: 0; }.flow-canvas { height: 64vh; min-height: 440px; }.flow-inspector { top: auto; bottom: 8px; left: 8px; width: min(300px,calc(100% - 16px)); max-height: 45%; }.flow-legend small { flex-basis: 100%; margin-left: 0; } }
</style>
