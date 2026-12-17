# R900 — statistics and worker update from the WebUI

This document is for an offline stand without SSH/Docker on the host: the
operator only has the WebUI, but needs to collect statistics and (optionally)
update the worker image.

## 1. Collecting statistics without host access

WebUI → **Diagnostics** → **Download diagnostics archive**.

The archive is assembled by the balancer and contains:

- `summary.json` — service versions, flags, window, profiles, cluster state;
- `balancer-logs.txt/json` and `logs-meta.json`;
- `failures.json`;
- `backends/<id>.bundle.zip` — the diagnostic archive of each worker;
- `backends/<id>.info.json`, `.flags.json`, `.error.txt` — if the worker did
  not respond, the reason goes into a separate file;
- `README.txt`.

This works even when direct SSH to the nodes is unavailable: the balancer
itself contacts the workers on their ports. If a worker is unreachable, the
archive keeps `backends/<id>.error.txt` with the code/timeout — that is also an
answer for analysis.

## 2. Updating the worker image from the WebUI

The capability is **opt-in**: disabled by default. Mechanism:

```text
WebUI (admin) → POST /api/v1/admin/worker/update
  → docker pull <repo>:gpu-<tag>
  → docker compose -f <project>/deployments/docker-compose.stack.yml
      --env-file <project>/deployments/.env --profile worker
      up -d --no-deps --no-build --force-recreate cppworker-gpu
```

`--profile full` is now **control plane only** (loadbalancer+webui).
`cppworker-gpu` and `imageworker` are in `worker`; the all-in-one is started
with `--profile full --profile worker`. Therefore recreating the worker uses
`--profile worker` and does not bring up an extra balancer on the remote
worker host.

What needs to be configured once on the host:

1. The balancer image must contain `docker-cli` and `docker-cli-compose`
   (they were added in R900 to `docker/balancer/Dockerfile`).
2. In `deployments/.env`:

   ```env
   LB_WORKER_UPDATE_PROJECT_DIR=/absolute/path/to/ollamalegion
   DOCKER_GID=999
   # if needed:
   # LB_WORKER_UPDATE_IMAGE_REPO=registry.example/ollama-legion/cppworker
   ```

   `DOCKER_GID` is the GID of `docker.sock`:

   ```sh
   stat -c '%g' /var/run/docker.sock
   ```

3. Start/recreate the balancer with the override:

   ```sh
   docker compose -f deployments/docker-compose.stack.yml \
     -f deployments/docker-compose.worker-update.yml \
     --env-file deployments/.env --profile full up -d loadbalancer
   ```

   The override mounts `docker.sock` and the project **at the same absolute
   path**, otherwise the relative compose bind mounts (`../models`, `../config`)
   resolve to container paths, not host paths.

4. In the WebUI: **Diagnostics → Worker image update**, enter a tag
   (for example `r900-sm86`) and press **Update worker**.

The UI shows the status `running/done/failed` and the output of `docker pull` /
`docker compose` (the last 64 KB).

### Where the updater actually runs (important for a remote worker)

The updater runs `docker` **on the Docker host where the balancer container is
running**. Therefore:

- **all-in-one** (`--profile full --profile worker` on one machine): the WebUI
  button updates the local `cppworker-gpu`; docker.sock is required on this
  machine.
- **control + remote worker** (`full` on one machine, `worker` on another):
  the WebUI on the control machine has no access to Docker on the remote worker
  host. The button on the control host will update only the local worker (if
  there is one). For a remote worker, an updater **on its host** is needed
  (local docker.sock + the compose directory) or a separate remote updater
  endpoint — in R900 it is not in the `worker` profile.

That is, "the button in the WebUI" does not proxy Docker over the network:
Docker access must be on the machine where the worker container actually lives.
This is a deliberate security boundary; do not mount the control host's
docker.sock into the network for remote updates.

### Security

`/var/run/docker.sock` gives the balancer container root-level capabilities on
the host. Enable it only on a trusted stand; do not expose the WebUI admin port
to the outside. The route is available only to an administrator and only via
POST with CSRF. Only fixed repo/service names are updated; the tag is checked
by a regex.

### Docker group (if the balancer runs natively, not in a container)

If the `docker` CLI runs as a regular user and you do not want to use `sudo`
every time:

```sh
sudo usermod -aG docker "$USER"
newgrp docker
```

After that you need to log in again (or run `newgrp docker` in the current
shell). Check:

```sh
docker ps
```

For the container variant no user is needed: the override uses `group_add`
with `DOCKER_GID`.

### Multi-architecture image for the second stand

The second stand needs an image built for all three architectures:

```text
CUDA_ARCH=75;86;120
```

An example tag for the WebUI: `r900-multiarch` (image
`ollama-legion/cppworker:gpu-r900-multiarch`). An image with only `86` cannot be
installed on ASTRA/WIN (sm_75) — the worker will fail with "no kernel image".
When updating via the WebUI, enter the tag without a prefix or with `gpu-`.

### Offline registry

If the stand has no access to a registry, `docker pull` will fail — this will be
visible in the status. The image can be preloaded on the host (`docker load`)
and a local registry/tag can be used. The UI does not download arbitrary
archives.
