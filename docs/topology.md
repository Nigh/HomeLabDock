# Topology

The Topology view combines declared inventory with a separate view of live Client connections. Declared links and dependencies come from `inventory/connections.yaml` and `services.yaml`; observed links show the Client management tunnel to the HomeLabDock Server. A successful management heartbeat does not imply that the host's services are healthy.

Use the Declared and Observed switches to filter each source, the connection selector to narrow declared relationship types, and the global search and host-state filters to narrow graph nodes. Host cards group declared services and may be collapsed. Drag nodes to arrange the graph; positions are stored in the current browser's local storage. Reset layout restores the generated arrangement. Pan, zoom, fit, and minimap controls are provided by Svelte Flow.

Docker, systemd, PM2, and explicitly configured FRP candidates are loaded only after the operator enables the candidate switch. At most 100 unverified candidates are shown. They remain visually distinct and never modify declared inventory. Candidate observations older than three minutes are marked stale. Docker discovery is selected when a Docker socket is configured by default; systemd and PM2 can be selected explicitly when the Client has access to the relevant host service manager. FRP candidates show configured forwarding endpoints but do not create observed topology edges or establish tunnel health.

Select a node or edge to inspect available inventory, health-check, discovery, or management state. Host details can show bounded socket observations, but the graph does not infer service dependencies from them or display them as edges. Declare relationships explicitly when they are known; incomplete observations do not overwrite intended topology.
