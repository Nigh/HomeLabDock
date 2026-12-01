# Host metrics

The Client samples CPU, memory, load, uptime, network counters, and (on Linux) cumulative disk read/write bytes from its configured procfs root. CPU utilization excludes `/proc/stat` guest counters from the aggregate total because Linux already includes them in user/nice time. The standard Docker Compose deployment mounts host procfs at `/host/proc`, so host counters are visible without host PID mode. Filesystem capacity is separate: it is disabled unless `HOMELABDOCK_FILESYSTEM_ROOT` points at a mounted filesystem.

Disk byte counters sum the sector read and written counters reported by every visible `/proc/diskstats` row (512 bytes per sector). Stacked devices such as device mapper, RAID, and their underlying devices can report the same I/O more than once, so these totals and derived rates are an approximate host-wide activity signal, not physical-device accounting. Mounting an alternate procfs or a non-Linux Client may leave disk I/O unavailable.

The UI derives read/write bytes per second only when two retained samples have increasing timestamps and nondecreasing counters. A first sample, counter reset, missing history, or unavailable procfs counter has no rate. Historical samples use bounded SQLite time buckets and metric retention; counter series keep the maximum counter observed in each bucket so history queries remain bounded.
