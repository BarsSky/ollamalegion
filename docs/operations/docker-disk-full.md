# Docker Desktop disk is full: the engine does not start

## Symptom

- Docker Desktop starts, but the engine does not come up:
  `docker version` -> `Error response from daemon: Docker Desktop is unable to start`;
- `docker ps`, `docker compose up` answer `failed to connect to the docker API at
  npipe:////./pipe/dockerDesktopLinuxEngine`;
- in `%LOCALAPPDATA%\Docker\log\host\com.docker.backend.exe.log*`:

  ```
  service containerd failed: panic detected in containerd:
  unexpected fault address 0x7... fatal error: fault
  [signal SIGBUS: bus error code=0x2 addr=0x7...]
  go.etcd.io/bbolt/internal/common.(*Page).FastCheck(0x7..., 0x...)
  ```

- in "My computer" the volume holding the Docker data disk is free "at zero"
  (live case 2026-11-26: `D:` 399.98 GB, free **0.01 GB**).

## Cause

This is NOT containerd corruption and not a Docker failure. `containerd` keeps its
metadata in a bbolt database and reads it via `mmap`. When the host volume
overflows, the data disk file (`docker_data.vhdx`) cannot grow/allocate a block,
reading a database page fails with SIGBUS - containerd dies at startup and the
engine follows. "Fixing broken containerd" is pointless: it crashes correctly
because there is nowhere to write.

A common problem of this particular stand: the Docker data disk lives on the same
volume as the models (`MODELS_DIR`) and game libraries. Builds accumulate cache and
old image tags (`r261126-r79x` for every re-release), and the volume fills up
unnoticed.

## What to do (in order, from soft to hard)

1. **Measure, do not guess**

   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\check-docker-disk.ps1
   ```

   The script shows where the Docker data disk lives, how much is free on its
   volume and (if the engine is alive) what exactly grew (`docker system df`). It
   deletes nothing.

2. **If the engine still answers** - free space from inside:

   ```powershell
   docker builder prune -f                       # build cache is the biggest chunk
   docker image prune -a --filter "until=168h"   # images without containers older than a week
   docker system df -v                           # detailed view of what grew
   ```

   Space is freed INSIDE the guest FS; the `docker_data.vhdx` file on the host does
   not shrink by itself.

3. **Compact the disk file on the host** (returns space to the volume holding the
   vhdx). Only with Docker stopped and as administrator.

   **Run `fstrim` first, or compaction frees almost nothing.** ext4 inside Docker
   Desktop is mounted without `discard` (live fact 2026-12-10: `/dev/sdd` ->
   `/mnt/docker-desktop-disk` with `rw,relatime`), so from the VHDX's point of view
   deleted files still look occupied. `compact vdisk` without TRIM reclaims about
   zero: the host simply does not know which blocks are free. The order is:

   ```powershell
   # 1) while Docker is STILL RUNNING - tell the disk which blocks are free
   wsl -d docker-desktop -- sh -c "sync; fstrim -v /mnt/docker-desktop-disk"

   # 2) stop Docker: the vhdx must be detached
   docker desktop stop
   wsl --terminate docker-desktop

   # 3) compact (must be elevated)
   diskpart
     select vdisk file="D:\Docker\disk\docker_data.vhdx"
     attach vdisk readonly
     compact vdisk
     detach vdisk
     exit
   ```

   `scripts/compact-docker-vhdx.ps1` does all of it (checks admin, runs fstrim,
   stops Docker, compacts, prints before/after and starts Docker again):

   ```powershell
   Start-Process powershell -Verb RunAs -ArgumentList @(
     '-NoProfile','-ExecutionPolicy','Bypass','-File',
     'C:\Ollama\ollamalegion\scripts\compact-docker-vhdx.ps1'
   )
   ```

   Data inside the disk is not lost: blocks the guest FS no longer uses are
   removed.

4. **If the engine does not start at all** (our case: SIGBUS on every start) -
   space cannot be freed from inside, and compaction needs free space and an
   administrator. Then the only way is to remove the data disk entirely:

   ```powershell
   # Docker Desktop and WSL are stopped
   Remove-Item "D:\Docker\disk\docker_data.vhdx" -Force
   ```

   **Honest cost:** ALL Docker images, containers and named volumes are lost.
   Models, configs and compose files do not disappear - they are in `MODELS_DIR`
   and in the repository. Then the stand is rebuilt:

   ```powershell
   ./scripts/release-all.ps1 -Tag r261126-rNNN -Services @('cppworker','balancer','webui','agent')
   ```

   Live measurement 2026-11-26: removal freed **123 GB**; a full cppworker rebuild
   (CUDA, three architectures `CUDA_ARCH=75;86;120`) takes tens of minutes - that
   is a normal price, not a "slow Docker".

## A separate cause: model downloads went INTO THE CONTAINER LAYER (R863)

**Symptom.** A model was deleted (or disappeared after a failed download), but disk
space did not come back; `docker system df` shows a bloated writable layer while
`MODELS_DIR` on the host is unchanged.

**Cause.** Before R863 the default download directory was `./downloads`, that is
INSIDE the container (writable layer). Models live on the bind mount (`../models`
-> `MODELS_DIR`), while a 16-gigabyte download file stayed in the container layer.
On Windows/Docker Desktop the layer lives in `docker_data.vhdx`: the file is gone
but the blocks in the virtual disk remain - space is freed only by compacting the
disk.

**What changed (R863).**

| What | How it is now |
|---|---|
| default download directory | `<modelsDir>/.downloads`, that is on the SAME volume as models (`internal/cppbackend/config.go: Config.ResolveDownloadsDir`) |
| explicit path | `downloadsDir` in the worker config or `CPPWORKER_DOWNLOADS_DIR` still wins: downloads can be moved to a separate fast disk |
| `./downloads` in the config | treated as "not set" (historical default), so the fix reaches already configured stands |
| is it visible where we download | the worker startup line `huggingface: downloads dir` with `dir` and `models_dir` |
| model inventory | the scanner skips hidden directories: `<modelsDir>/.downloads` does not look like a model, and multi-gigabyte `.download` files are no longer read by the scan |

**One caveat.** R863 does not shrink an already bloated vhdx: new downloads no
longer go into the layer, but the old blocks must be freed once manually - `fstrim`
before stopping Docker, then compact the virtual disk
(`scripts/compact-docker-vhdx.ps1` or step 3 above). Without `fstrim`,
`compact vdisk` frees almost nothing.

## Prevention

- Keep at least 10 GB free on the Docker data disk volume; 3 GB is already an
  accident.
- Do not keep anything large and growing on the same volume (models, game
  libraries, archives) - otherwise 0 bytes again.
- Review old image tags after every release: `docker image ls` accumulates
  `r261126-r79x`; `docker image prune` by age removes tens of GB.
- Run `scripts/check-docker-disk.ps1` before a long build (exit 1 = building is
  pointless, the engine will fail the same way).

## What NOT to do

- "Repair containerd", delete its `meta.db`, disable containerd-snapshotter - this
  treats a symptom of another class of failures and loses data without reason.
- Run `Optimize-VHD`/`diskpart compact` while Docker is running - the file is busy.
- Assume "Docker broke": in this incident Docker is the victim, the host ran out
  of space.