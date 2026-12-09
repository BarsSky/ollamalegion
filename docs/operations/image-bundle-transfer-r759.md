# Moving an image model to another node: why "not all files" and how it is checked (R759)

**Audience.** An operator moving an image model (bundle) from one imageworker to
another who wants to be sure ALL files of the group arrived.

## What a bundle is

An image model is a **directory** (bundle) of several files: diffusion (GGUF or
safetensors), VAE, text encoders, `profile.json` (the passport: roles, repos, file
names) and sometimes `sd-server.config.json`. Total 10-16 GB. A transfer is a tar
stream of the directory: the source serves
`GET /api/image/models/export?name=<bundle>`, the receiver unpacks
`POST /api/image/models/import?name=<bundle>&bytes=...&files=...`.

## Why not everything was copied before

1. **Nested directories were left out of the stream.** The export read the bundle
   directory one level deep, so files in subdirectories (a typical HF repository
   layout: `split_files/...`, `text_encoders/...`) were simply not included in the
   tar - and the transfer reported success. Since R759 the export is recursive:
   every bundle file, including nested ones, travels with relative paths and the
   receiver reproduces the layout.
2. **A partial stream was indistinguishable from a complete one.** The receiver
   can verify `bytes` (total size) and `files` (file count), but the balancer did
   not pass them; and a tar cut **on a file boundary** reads as a normal archive
   end. Since R759 the balancer passes the expected numbers and after the import
   **itself** compares the receiver's composition with the source (HEAD of the
   receiver's export): the file count and size must match, otherwise the target is
   marked failed with numbers ("receiver has 3 files instead of 5").

## What counts as "all files"

All **regular files** of the bundle directory are transferred, including hidden
files (`.ollamalegion-bundle.json` is part of the passport). Deliberately NOT
transferred:

- hidden **directories** (`.cache` is the downloader's service directory: locks,
  metadata);
- symlinks (they may point outside the bundle).

Both cases are written to the worker log as
`bundle export: часть записей каталога не переносится` with the list - so "all" is
defined explicitly, not by silence.

## How to check a transfer

1. The "Share model" panel shows per target not only bytes but also the
   **composition**: "files: 5 of 5" for a completed target. If a target finished
   with a verification error, it shows "files: 3 of 5" and the reason.
2. After the transfer, on the receiver: `GET /api/image/models` lists the model,
   and `GET /api/image/models/<name>` shows every file with `present: true`.
3. If the target already exists partially, enable "Overwrite if the model already
   exists on the receiver": without it the transfer is skipped (`skipped`), because
   pushing gigabytes over an existing directory without explicit consent is not
   allowed.

## What to do when the check does not match

- Repeat the transfer with the "Overwrite" checkbox: the receiver unpacks the tar
  again into a temporary directory and replaces the bundle entirely.
- Check free space on the receiver (the balancer refuses in advance when it is not
  enough: "receiver has little space: need ~14.2 GB, free 9.3 GB").
- Look at the source worker's log: if it could not open a bundle file, the stream
  breaks, and now it is visible as an incomplete transfer instead of a success.

## Related documents

- [troubleshooting.ru.md](troubleshooting.ru.md) - general incident analysis.
- [gpu-temperature-r757.ru.md](gpu-temperature-r757.ru.md) - temperature and
  throttling (why generation is slow).
- [repeated-answers-r758.ru.md](repeated-answers-r758.ru.md) - why the model answers
  "the same thing".