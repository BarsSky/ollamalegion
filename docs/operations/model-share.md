# Moving models between backends ("Share model"), R868

The transfer copies a model from one node to another through the balancer: the
source streams the files, the receiver writes them into its models directory and
rescans the inventory. The nodes do not need a direct network path — both only
need to reach the balancer.

## What can be transferred

- **A single `.gguf`** — one file, as before (R89).
- **Split GGUF** — several parts (`model-00001-of-00002.gguf`, ...). Since R868
  ALL parts are transferred; before that only the first one was copied, leaving
  the receiver with a model llama.cpp cannot load.
- **Image bundle** — the whole directory, with a file-count check (R759).

## How to start

- WebUI: "Backends" -> "Share model", pick the model, targets and (optionally)
  overwrite.
- API: `POST /api/v1/models/share` with
  `{"source":"<id>","model":"<name>","targets":["<id>"],"overwrite":false}`;
  progress — `GET /api/v1/models/share/{id}`, cancel —
  `POST /api/v1/models/share/{id}/cancel`.
- Per-target result: `state` (`done`/`partial`/`failed`/`skipped`),
  `bytes`/`total`, `totalFiles`/`filesCopied`, `error`, `note`.

## Worker contract (R868)

- `GET /api/models/export/manifest?name=<model>` — the composition: `fileCount`,
  `totalBytes`, `split`, `complete`, `parts[]` (`name`, `index`, `sizeBytes`).
- `GET /api/models/export?name=<model>&part=N` — the file of part N. Without
  `part`, a split model returns 409 `split_model_requires_part`: silently
  serving the first part is not allowed.
- `POST /api/models/import?filename=<part name>&size=<bytes>[&overwrite=1]` —
  receives the file, verifies the size and writes it atomically (`.importing` ->
  final name), then rescans the inventory.

## What the balancer verifies

- **Source**: the manifest before the first byte. `complete=false` (not all parts
  on disk) means the transfer does not start. An old source without a manifest
  that returns a name like `-00001-of-00002.gguf` is refused with "the source
  worker is older than R868": an incomplete model is worse than an honest error.
- **Receiver**: after all parts its manifest is compared — part count, total
  bytes and `complete`. If the receiver is old (no manifest), at least every part
  name must be present in `/api/models/files`. A mismatch is `failed` with the
  numbers instead of a green report.
- **Space**: checked against the sum of all parts before the first byte.
- **Donor**: a donor node cannot be a receiver (R824).

## Cancel and retry

Cancellation acts between parts: the started part either finishes or fails with a
stream error, the next one never starts. The receiver may keep the parts already
accepted — retrying with `overwrite=1` completes the missing ones and replaces
the existing files. Without `overwrite`, a target that already has the model
(including an incomplete set) is marked `skipped`, so gigabytes are not moved
again for nothing.

## Diagnostics

- Job summary: `totalFiles` is the expected number of parts, `filesCopied` the
  number that arrived; for a split model that answers "did every part make it".
- Balancer logs: `model share finished`, `model share: split-модель на приёмнике
  не совпала с источником`; worker logs: `model imported from another backend`.
