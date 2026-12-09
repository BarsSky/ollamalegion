# Split GGUF: how the worker sees and loads a model made of several files

**Date:** 2026-12-06 · **Status:** R860/R861, verified on the stand.

## 1. What llama.cpp can do

Split GGUF is an ordinary model cut into parts:

```
Qwen4-35B-A3B-Q8_0-00001-of-00004.gguf
Qwen4-35B-A3B-Q8_0-00002-of-00004.gguf
Qwen4-35B-A3B-Q8_0-00003-of-00004.gguf
Qwen4-35B-A3B-Q8_0-00004-of-00004.gguf
```

llama.cpp loads such a model **by the path to the first part**. The number of
parts lives in the GGUF metadata (`split.count`); the loader finds the neighbouring
files in the same directory itself (`src/llama-model-loader.cpp`,
`llama_get_list_splits`). If you pass the second part, the loader refuses:

```
model must be loaded with the first split
```

That is why the contract for any code above llama.cpp is simple:

1. all the parts live in **one directory**;
2. the names follow `*-00001-of-0000N.gguf` (llama.cpp writes five digits);
3. the **first** part is passed to the loader;
4. the parts must not be renamed or replaced individually.

`llama-gguf-split` with an OUTPUT that already contains `.gguf` writes a second
`.gguf` into the name: `model.gguf-00001-of-00002.gguf`. Both name variants are
supported.

## 2. What was broken in cppworker before R860

llama.cpp had nothing to do with it: the error lived in the worker's inventory and
resolver.

| Place | What happened |
|---|---|
| `model_manager_scan.go` | every shard landed in the inventory as a separate model |
| `model_manager_resolve.go` | a name/path could open a shard that was **not the first** → a llama.cpp refusal |
| `/api/models` | every part had its own size/profile/card |
| load progress | was counted from the size of one shard |
| `handleDeleteModel` | one part was deleted, the rest stayed as a "model" |
| the profile/canonical name | were taken from the shard's name (`...-00001-of-...`) |

Which means a local model made of two files was formally "loaded", but the
llama.cpp contract was violated: the worker could pass a file that was not the
first, and the size and the profile described a piece rather than the model.

## 3. How it is done now

`internal/cppbackend/split_gguf.go` — the single place where the names are parsed:

- `SplitGGUFPart` parses `base-00001-of-0000N.gguf` and
  `base.gguf-00001-of-0000N.gguf`, checks `1 <= part <= total`;
- `CanonicalGGUFFilename` yields the logical model name (`base.gguf`);
- `IsSplitGGUF` distinguishes a part from an ordinary file.

`mergeSplitGGUFModels` in the scanner assembles the parts into **one** record:

- `Filename` — the canonical name;
- `Path` — the **first** part (that is what llama.cpp receives);
- `SizeBytes` — the sum of the sizes of all the parts found;
- `SplitParts`, `SplitPartsPresent`, `SplitComplete` — the completeness of the set;
- `SplitPartPaths` — all the parts (deletion, diagnostics).

The resolver (`FindModelByPath`, `ResolveModelPath`, `GetModelMeta`) accepts the
name of any part, a name without `.gguf` or the canonical name, and always returns
the first part. An absolute path to an ordinary file outside the models directory
is not replaced by an inventory model with the same name.

If the parts were copied just now and the background `ScanModels` has not refreshed
the inventory yet, the handlers do not wait for the next scan: `splitPartsOnDisk`
reads the directory, finds the parts by the suffix `-000NN-of-000MM.gguf` and
returns the first one; the size for the progress and the list for deletion are
assembled from those files. That is why a load by the second part right after
copying does not reach llama.cpp with the second file.

Loading (`handleLoadModel`, `handleLoadWithParams`) normalizes the path before
`llama_model_load_from_file`; the progress and `size_bytes` take the total size;
`gpu_layers_actual` shows the actual offload rather than the requested `-1`.

Deletion (`handleDeleteModel`) unloads the model and deletes **all** the parts from
`SplitPartPaths`; a missing part does not turn the deletion into an error.

An incomplete set stays visible (`splitComplete=false`): llama.cpp will refuse
anyway, but the operator sees the reason instead of "the file is not there".

## 4. Boundaries

- The worker **does not assemble** a split model and does not glue the files
  together: llama.cpp does that.
- The parts must be a complete set; loading one part is meaningless.
- The name and the directory of the parts must not be changed.
- The `split.count` from the metadata and the files actually found are compared by
  quantity; extra/missing parts are visible in `/api/models/files`.

## 5. Verification

Unit tests: `internal/cppbackend/split_gguf_r860_test.go` (grouping, the first
part, the size sum, an incomplete set, canonical names, an absolute path outside
the models directory).

A live run on the stand (R861, the standard image 75;86;120, three parts of
Qwen3-4B):

```
/api/models/files:
  name="split-test-4b.gguf" size=2497281440 splitParts=3
  splitPartsPresent=3 splitComplete=true

load by the second part:
  /app/models/split-test-4b.gguf-00002-of-00003.gguf
  → starting loadingSizeBytes=2497281440 (the sum, not the first shard)
  → path=/app/models/split-test-4b.gguf-00001-of-00003.gguf
  → size_bytes=2497281440, gpu_layers_actual=37 (36 layers + output)
  → offload_degraded=false, the chat answered "Paris"

deletion by the second part:
  {"status":"deleted","name":"split-test-4b"}
  ls /app/models | grep split-test → NO_SPLIT_FILES
```

The same set was checked with a rename already after the container start (the
background inventory had not seen the new names yet): a load right by the second
part gave `path=...-00001-of-00003.gguf`, `loadingSizeBytes=2497281440`, after the
load `gpu_layers_actual=37`, the answer `Paris`; the deletion again wiped the whole
set.

## 6. Why this is a separate layer and not "let llama.cpp figure it out"

llama.cpp can read a split, but it cannot:

- show a split model as one card in the inventory;
- accept any shard as the model name;
- add up the sizes for the VRAM planner;
- delete all the parts with one command.

These responsibilities belong to the worker. While they were smeared across the
scanner and the resolver, "split support" existed only in llama.cpp and not in the
worker's API — hence the "model must be loaded with the first split" error on the
second part.
