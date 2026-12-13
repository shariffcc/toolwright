# tw docker

What the local Docker daemon is running, what is broken, and how much disk
it all takes.

```
tw docker [--json|--plain]
```

**Containers.** All of them, running or not, problems first:

- **unhealthy**: the image's healthcheck is failing;
- **restarting**: Docker is restarting it (probably crash-looping);
- **exited** with a non-zero exit code (exit 0 means it finished, which is
  fine), or **out of memory** when the kernel's OOM killer stopped it;
- **dead**.

For each: image, state with health or exit code, restart count, published
ports (`8080->80/tcp`; an address is shown when bound to one only), and for
running containers CPU and memory. CPU is per CPU as in `docker stats`:
100% is one CPU fully busy. tw samples every running container at once (8
at a time, at most 10 seconds overall), and the sample takes about a
second because Docker measures twice.

**Log size** is the size of the container's `json-file` log. Those files
live under `/var/lib/docker`, which only root can read: without sudo the
column says `needs sudo`, and a warning says so once. Containers with
another log driver have no log file on the host (`-`).

**Images, volumes, networks, disk.** Image and volume counts with the
dangling images (untagged, unused) and unused volumes and what they take,
the network names, and Docker's disk use by category as `docker system df`
counts it (image layers shared between images counted once). `tw clean
docker` removes dangling images and stopped containers; volumes are never
removed by tw.

**Access.** tw talks to the socket in `DOCKER_HOST` (`unix://` only) or
`/var/run/docker.sock`. No socket: a warning and exit 0. No permission:
exit 4 with the fix (the `docker` group, or sudo).

## Example

```console
$ tw docker
4 container(s), 2 running, 2 with problems
NAME     IMAGE       STATE                RESTARTS  CPU%  MEM        LOG         PORTS
api      app:latest  running (unhealthy)  0         87.5  300.0 MiB  -           -
worker   app:latest  restarting           12        -     -          needs sudo  -
web      nginx:1.27  running (healthy)    0         1.5   20.0 MiB   48.0 MiB    8080->80/tcp, 127.0.0.1:9000->9000/tcp
migrate  app:latest  exited (0)           0         -     -          -           -

  images:   12 (3 dangling, 450.0 MiB)
  volumes:  5 (2 unused, 1.2 GiB)
  networks: app_default, bridge, host, none
  disk:     images 5.0 GiB, containers 12.0 MiB, volumes 2.0 GiB, build cache 800.0 MiB
```

## JSON

`data` has `available`, `containers[]`, `running`, `problems`, `images`
(count, dangling, dangling_bytes), `volumes` (count, unused,
unused_bytes), `networks[]` (name, driver, scope) and `disk`
(images_bytes, containers_bytes, volumes_bytes, build_cache_bytes; null
when Docker did not answer in time).

Each container has id, name, image, state, status (Docker's text), health
(empty without a healthcheck), restarts, exit_code, oom_killed, ports[]
(ip, private_port, public_port, proto), stats (null unless running:
cpu_percent, cpu_known, mem_usage, mem_limit, mem_percent), log_bytes (null
when unknown), log_needs_root (the log exists but only root can read it)
and problem (`unhealthy`, `restarting`, `exited`,
`oom_killed`, `dead`, or absent).

## Exit codes

0, also with problem containers (they are highlighted) and without Docker
(with a warning). 4 without permission to use the socket. 1 if the daemon
fails. 2 for a bad flag.
