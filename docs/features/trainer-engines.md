# Training engines: contract, showcase and what each one teaches

**Version:** 1.0 (2026-12-04, R845)

One contract — many engines. The worker (`trainer`) does not know how a specific
method is trained; it knows that an engine has a descriptor (what it teaches, which
data, requirements), a pre-run validation, an argv plan and an artifact list. Therefore
adding an engine means a descriptor and a script, not editing the queue, progress and
cancel.

```
GET  /api/train/engines           showcase: id, "what it teaches", data, requirements, status
GET  /api/train/engines/{id}      engine card (+ dataset example, docs)
POST /api/train/engines/validate  dry-run: assembled argv, problems, dataset format
POST /api/train/jobs              run (202) — with the active engine
```

`GET /api/train/capabilities` also returns the showcase (field `engines`) and the active
engine — the "Training" page reads it so as not to call two endpoints for one thing.

**The "Training" page** (R845/R846/R847/R848): a card for each engine with "what it
teaches" and requirements; an expandable "Parameters, data and artifacts" block;
engine selection in the run form (not-ready engines are visible but unavailable); dry-run
via the "Check" button; the "Custom engine (engine.json)" form; and in the run list —
which engine type computed the job and whether it contains a copy of the manifest.

## 1. Statuses

| Status | What it means | What the operator sees |
|---|---|---|
| `ready` | the engine script is in the image | can be run |
| `missing_script` | the engine is declared, but its script is not in the image | "wrong image": this is a build failure, not "soon" |
| `planned` | the engine is in the showcase, implementation does not exist yet | what it will teach + what exactly needs to be delivered |

Status is computed from the presence of the script, not from python packages: checking
`import torch` takes seconds, while the showcase is requested on every page view.
Packages are checked in dry-run — where the operator deliberately asks "check
this engine".

## 2. Common to all engines

- **Data** — `.jsonl` from the `TRAINER_DATASETS_DIR` directory; the format is checked against
  the engine's requirements BEFORE launch (messages / prompt / text / alpaca / sharegpt;
  for planned ones — preference / pairs / classified).
- **argv, not shell** — the engine command is an argument list; a path with a space
  or `;` remains a single argument.
- **run.json is mandatory** — the "completed" card uses it to prove that the run
  computed something; the artifact collector does not take paths with `..`.
- **Progress** — lines `PROGRESS step=… total=… loss=…` and `STAGE <phase>`; they are
  written to `progress.jsonl` next to the log.
- **Cancel and timeout** arrive through the context: the engine must terminate, not
  finish writing a checkpoint after cancel.

## 3. sft-qlora

**What it teaches:** how to teach a model your own style without retraining it completely.
LoRA — low-rank matrices (1–2 % of weights), 4-bit base: the map needs 6–8 GB
instead of 24+.

**Data:** `messages`, `prompt+response`, `text`, `alpaca`, `sharegpt`.

**Artifacts:** `adapter/adapter_model.safetensors`, `adapter/adapter_config.json`,
`run.json`, `progress.jsonl`.

**Parameters:** steps, seq, lr, batch, `resumeFrom` (continue from a checkpoint of
another job). Base — `base` in the body or `TRAINER_BASE_MODEL`.

**Limitations:** 4-bit QLoRA requires CUDA; continuation is possible only from a run
that has `adapter/` and a saved step.

## 4. merge-export

**What it teaches:** how to get inference weights from an adapter. Merging LoRA with the
base is not training: no steps, no map needed (CPU by default), but it is exactly
this step that closes the "trained → launched" loop.

**Inputs:** `adapter` — run id (inside `adapter/`), `base` — base directory or
HF repo id (by default taken from the run's `run.json`), `dtype`
(`bfloat16|float16|float32`), `out` — result directory name (by default `merged`).

**Artifacts:** `<out>/config.json`, `<out>/model.safetensors`,
`<out>/tokenizer*` (if the tokenizer could be saved), `run.json`.

**Limitations:** the base must have the same architecture and size as during
training; GGUF is not built here (there is no llama.cpp converter in the trainer image) —
the output is safetensors, which the worker understands directly.

## 5. sft-full

**What it teaches:** how full fine-tuning differs from LoRA. ALL weights are updated:
better quality on your domain, but 3–4 times more VRAM and time; the checkpoint
weighs as much as the base.

**Parameters:** steps, seq, lr (default 1e-5), batch.

**Limitations:** the checkpoint weighs as much as the base; a 4B needs a ~24 GB card
(weights + gradients + optimizer). Full `sft_qlora.py` run is not used here:
it is a separate mode with a different cost of error.

## 6. dpo

**What it teaches:** alignment without RL infrastructure. The model learns to prefer the
chosen answer over the rejected one — a `chosen`/`rejected` pair instead of one "correct"
reply.

**Data:** `preference` — `{"prompt": …, "chosen": …, "rejected": …}`.

**Parameters:** steps, seq, lr, `beta` (0.1 — attachment to the reference model; lower —
farther from the base).

**How it is computed:** a LoRA adapter over the base, reference model — a frozen copy
of the base; DPO loss over chosen/rejected log-probabilities. Data in a different format
is rejected by dry-run before loading the model.

## 7. distill

**What it teaches:** how to transfer the behavior of a large model into a small one. The student
learns from the teacher's probability distribution (temperature, KL), not only from
correct answers.

**Parameters:** `teacher` (required), steps, seq, lr, `temperature` (2.0).

**Cost:** teacher and student in memory at the same time — hence VRAM ~16 GB on a
4B→0.6B pair; without `teacher` dry-run refuses before launch.

## 8. pretrain

**What it teaches:** how pretraining differs from SFT. The model learns to continue raw
text, not to answer in a dialogue: this is how a domain is added without breaking
instructions.

**Data:** `text`.

**Parameters:** steps, seq (1024), lr.

**Honest limitation:** here CPT is done with a LoRA adapter (r=64), not full
weights: full CPT of a large base requires tens of GB of VRAM and hours. LoRA-CPT
adds a domain more cheaply and remains removable.

## 9. embed

**What it teaches:** contrastive learning — the model learns to place texts close in meaning
next to each other. This is search and clustering, not generation.

**Data:** `pairs` — `{"anchor": …, "positive": …}` (+ optionally `negative`).

**Parameters:** steps, seq, lr, `temperature` (0.05).

**How it is computed:** mean-pooling + InfoNCE, negatives — in-batch (other positives).
The output is `config.json`/`model.safetensors` + tokenizer.

## 10. classify

**What it teaches:** lightweight supervised learning. A classification head is placed on top
of the model: cheaper than generation, but applicable only to a closed set of labels.

**Data:** `classified` — `{"text": …, "label": …}`.

**Parameters:** steps, seq, lr, `labels` (comma-separated; empty — taken from data
alphabetically).

**Output:** a sequence-classification model (`config.json`/`model.safetensors`) +
tokenizer; `run.json` records `labels` and `trainAccuracy` during the run.

## 11. Custom engine (manifest)

A custom engine is a directory on the worker volume: `<TRAINER_ENGINES_DIR>/<id>/engine.json`
plus a script next to it. The registry reads the directory at startup and after saving through the
API (`POST /api/train/engines/custom`), so editing the manifest does not require
rebuilding the image. Deletion — `DELETE /api/train/engines/custom/{id}`.

```json
{
  "id": "my-sft",
  "version": 1,
  "title": "My SFT on my own code",
  "teaches": "Shows how to add a custom loss without changing the worker",
  "inputFormats": ["messages", "prompt"],
  "paths": { "dataset": "required", "base_model": "required" },
  "command": ["python3", "{{engine_dir}}/train.py",
              "--dataset", "{{dataset}}", "--base", "{{base_model}}",
              "--out", "{{out_dir}}", "--lr", "{{param:lr}}"],
  "params": [{ "name": "lr", "type": "number", "default": 0.0002,
               "min": 0, "max": 0.01 }],
  "progressRegex": "^PROGRESS step=(?P<step>\\d+) total=(?P<total>\\d+)",
  "artifacts": ["adapter_model.safetensors", "adapter_config.json"],
  "requires": { "vramMb": 7000, "gpu": true, "script": "train.py",
                "pythonPackages": ["torch", "peft"] },
  "limits": { "timeoutSec": 7200 }
}
```

**Rules (checked before saving and before launching):**

| What | Requirement |
|---|---|
| `id` | lowercase Latin letters/digits/hyphen, 2–40; matches the directory name; built-in ids are not overridden |
| `command` | **argv**, not a string; launching a shell (`sh`, `bash`, `cmd`, …) is forbidden; shell metacharacters in an argument — an error |
| placeholders | only `{{dataset}}`, `{{base_model}}`, `{{out_dir}}`, `{{engine_dir}}`, `{{param:NAME}}`; the parameter must be declared |
| `paths.dataset` | `required` / `optional` / `none`; the file — only inside `TRAINER_DATASETS_DIR`; with `inputFormats`, the format is checked against the actual one |
| `paths.base_model` | `required` / `optional` / `none`; the directory — only inside `TRAINER_MODELS_DIR`, otherwise the value is treated as an HF repo id |
| `params` | types `int`/`number`/`string`/`bool`, unique names, `default` within `min..max` |
| `artifacts` | relative, without `..`; `run.json` is mandatory (the engine will add it) |
| `requires.script` | a relative path inside the engine directory; **saving without this file fails** |
| `requires.pythonPackages` | checked in dry-run (`python3 -c "import …"`), not on every showcase read |
| `progressRegex` | must compile (progress is parsed by the same scanner) |

**What a custom-engine dry-run provides:** the assembled argv (exactly what will go to
exec), validation of paths/data/parameters, package presence and a warning if the
engine is not active (the run uses the active one, `TRAINER_ENGINE`).

**Reproducibility.** Before every run a copy of the manifest `engine-manifest.json` is put
into the job directory, and its sha256 (`manifestHash`) is visible in the showcase
and in dry-run. If the manifest changed, this is visible by the hash, while the run kept its
version.

**Custom-engine traps.**

1. A manifest that references a missing script is not saved — otherwise the showcase
   would contain a `missing_script` engine that "exists" and never runs.
2. A broken `engine.json` on disk does NOT break the trainer (this is optional operator
   data), but it appears in `customProblems` of the `/api/train/engines` response:
   "engine is absent" and "engine is broken" are different states.
3. A custom id matching a built-in one is skipped with an explanation: a verified
   implementation cannot be replaced by a file.
4. `{{param:NAME}}` without a default value and without a field in the job body —
   refusal: substituting an empty string for a number means getting an obscure
   python failure.

## 12. Traps

1. **Status `planned` is not "soon".** It is an honest line "no implementation";
   the form must refuse before enqueueing, not fail inside python.
2. **`missing_script` is an image defect**, not a config one: the script is declared
   by the descriptor, so it must exist at the specified path.
3. **The engine is not selected by the client in the job body.** The active engine is set
   by `TRAINER_ENGINE`; a dry-run of a different engine warns that the run will use the
   active one.
4. **Artifacts — only from the plan/descriptor.** A list with `..` or an absolute
   path is not assembled: otherwise a manifest (later — a custom one) would become a command
   to the filesystem.
5. **`method` in the job body is about the training method, not the engine.** `merge-export`
   has no methods: it is post-processing.

## 13. Checks

```powershell
# contract, registry, dry-run, custom engines (without GPU and torch)
go test -race ./internal/trainrun/

# showcase on the page (without a browser)
node webui/tests/training-engines-r845.test.js
```

**Check in the REAL image** (`trainer:torch`, 2026-12-04, R850): the image was
built in ~13 minutes (torch 2.14.1+cu126, transformers 5.25.1, peft 0.22.0,
bitsandbytes 0.50.2, accelerate 1.16.0, pyarrow 21.0.0; 9.7 GB) and checked
from the inside:

| What | Result |
|---|---|
| parquet → jsonl (R844) | parquet generated by pyarrow inside the image; the converter produced 2 lines: `messages` and `prompt+response` — both formats correct |
| `merge_lora.py` | `--help` works: torch/peft/transformers are imported, the CLI is complete |
| engine registry (R850) | 9 engines: `sft-qlora`, `merge-export`, custom `probe-engine` — `ready`; six — `planned` (at that moment) |
| custom engine from `TRAINER_ENGINES_DIR` | loaded from the mounted directory, `manifestHash` in the showcase |
| dry-run of the custom engine | `pythonPackages: [torch, pyarrow]` checked INSIDE the image — ok, argv assembled |
| dry-run qlora | full argv with image paths (`/app/train/sft_qlora.py`, `/data/datasets`, `/data/models`) |
| refusal before launch | `merge-export` without `adapter` → 400 with a reason |

**R851 check (image `trainer:r261204-r851`):** all six new engines were
checked FROM INSIDE the image: `--validate` on each (messages/preference/pairs/
classified/text — format and line count), `dpo` on an SFT dataset refused with code 2
and the text "the engine accepts preference"; the registry showed **8 of 8** `ready` with
parameters and artifacts, each dry-run assembled argv, and the worker container
accepted `engine` in the job body.

**Found by this check and fixed:** for built-in engines `{{engine_dir}}` substituted an empty
string, and argv pointed to `/sft_full.py` (root), although `Requires.Script` was correct —
dry-run "passed" because it checked one field, while the command went by another. Now
`engine_dir` for a built-in engine is the script directory, and the assembled argv is
checked for the existence of `.py` files, so this defect can no longer pass silently.

Run for a repeat check:

```powershell
docker build -f docker/trainer/Dockerfile --target torch -t ollama-legion/trainer:dev `
  --build-arg SERVICE=trainer ... .   # identity args — like the other services
docker run --rm --entrypoint python3 -v ${PWD}:/data ollama-legion/trainer:dev `
  /app/train/parquet_to_jsonl.py /data/train.parquet /data/train.jsonl
```

`--entrypoint` is mandatory: the image ENTRYPOINT is `tini -- /app/trainer`, and
`docker run image python3 …` would start the server instead of the script (it is easy to
lose half an hour on this).
