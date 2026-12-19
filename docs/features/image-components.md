# Missing image-bundle components (VAE / text encoder)

R710 (2026-11-24). This document answers one operator question: **the verdict says
"VAE, text encoder (LLM) are missing", and the repository does not contain those files —
what should be done?** Answer: add them from another repository right on the page, with
the buttons "Add VAE (default)" / "Add text encoder (default)" /
"Select from another repository…".

## 1. Why the components are not in the model repository itself

DiT families (Qwen-Image, FLUX, SD3, Z-Image, Chroma) in stable-diffusion.cpp
are loaded not as a single file, but as a set:

```
sd-server --diffusion-model qwen-image-Q4_K_M.gguf --vae ae.safetensors --llm qwen3vl_8b_int8.safetensors
```

Model authors publish **only diffusion weights** (that is what they trained),
while the VAE and text encoder are shared across the family and live in separate
repositories (ComfyUI exports, official Stability/BFL repositories,
quantized GGUF encoders). A typical example:

| repository | what is inside |
| --- | --- |
| `Comfy-Org/Qwen-Image-Edit_ComfyUI` | only diffusion files (+ LoRA) — neither VAE nor encoder |
| `Comfy-Org/Qwen-Image_ComfyUI` | `split_files/vae/qwen_image_vae.safetensors`, `split_files/text_encoders/…` |
| `abenzerps/Qwen-Image-2.1-Uncensored-GGUF` | `vae/qwen_image_2.1_vae_bf16.safetensors`, `text_encoders/qwen3vl_8b_int8_convrot.safetensors` |

So "download the model" and "download the bundle" are different actions, and the
compatibility verdict (R696) honestly says what the bundle is missing.

## 2. What each family needs

The catalog (`GET /api/v1/image/components/catalog?family=<f>`) returns the same as
the table below; the values were verified against the HF tree API (size is actual).

| family | required roles | default component |
| --- | --- | --- |
| `qwen_image` | `vae` + `llm` | VAE 242 MiB — `Comfy-Org/Qwen-Image_ComfyUI`; encoder 8.7 GiB — `abenzerps/Qwen-Image-2.1-Uncensored-GGUF` (Qwen3-VL 8B int8) |
| `flux` | `vae` + `clip_l` + `t5xxl` | VAE (ae) 320 MiB — `lodestones/Chroma`; CLIP-L 235 MiB — `comfyanonymous/flux_text_encoders`; T5-XXL Q4_K_M 2.7 GiB — `city96/t5-v1_1-xxl-encoder-gguf` |
| `flux2` | `vae` + `llm` | VAE FLUX.2 321 MiB and Mistral Small 3 fp8 16.8 GiB — `Comfy-Org/flux2-dev` |
| `sd3` | `vae` + `clip_l` + `clip_g` + `t5xxl` | `stabilityai/stable-diffusion-3.5-large` (repository **gated**: an HF token with an accepted license is required) |
| `z_image` | `vae` + `llm` | VAE 320 MiB and Qwen3-4B 7.7 GiB — `Comfy-Org/z_image_turbo` (fp8_mixed at 5.4 GiB is available) |
| `chroma` | `vae` + `t5xxl` | VAE 320 MiB — `lodestones/Chroma`; T5-XXL Q4_K_M — `city96/t5-v1_1-xxl-encoder-gguf` |
| `sdxl` | — (all-in-one) | VAE 320 MiB — `stabilityai/sdxl-vae` (useful when the checkpoint decoder produces artifacts) |
| `sd15` | — (all-in-one) | VAE 320 MiB — `stabilityai/sd-vae-ft-mse` |
| any other | — | no catalog: manual path only (see §4) |

The "default" column is exactly the components for which the interface shows the
"Add … (default)" button. A role can have several variants
(for example, VAE and encoder for Qwen-Image) — then the "default" button leads to
the standard one, while the others are available via manual selection.

## 3. How to do it in the interface

**HF tab → repository card → verdict.** Under the line
"missing: VAE, text encoder (LLM)" the following buttons appear:

- "Add VAE (default)" and "Add text encoder (LLM) (default)" —
  only if the catalog has a default component for that role;
- "Download missing (N)" — when there are two or more default components
  (adds them all at once with one confirmation);
- "Select from another repository…" — manual path: "HF repository" field,
  "Show files" button, a file list with roles (the server suggests them — the same
  heuristic as in the model file list), checkboxes, and "Add to bundle".

Before starting, a confirmation with numbers is shown:

```
Will add: VAE split_files/vae/qwen_image_vae.safetensors (242 MB) from Comfy-Org/Qwen-Image_ComfyUI
This is the standard component for family qwen_image.
License: apache-2.0
The file will be added to the bundle and downloaded with the other files.
```

After adding, the component is visible as a separate line in the verdict block (role, file,
repository, size, "remove" button) and goes into the common POST `/api/hf/bundle` with
its repository. The bundle check is recalculated immediately: the added role
disappears from "missing", and the next step remains.

**"Models on disk" page.** For a model with an incomplete bundle, the verdict column has
the same buttons. Here the component is added to the **already downloaded** directory:
POST `/api/v1/image/models/{name}/components` → the file is downloaded into the model
directory, the role is written to `profile.json`, the worker rescans the registry, and
the verdict is recalculated. Existing files are not overwritten: role `diffusion` cannot
be added through this endpoint, and a file whose name is already taken by another role
is rejected with conflict `409`. Progress is the usual one, on the "Downloads" tab
(`trackingId` of the form `<model>~components~<role>`), cancellation via "Cancel".

The warning after adding remains on the model card: "Added by default: VAE from …
(license: apache-2.0). Check the license before publishing results".

## 4. If the catalog does not know the family

For families outside the table (`other`, Wan, Pixar, etc.) the interface has **no**
"default" buttons — but "Select from another repository…" remains, and it honestly
says: "There is no catalog of standard components for family "wan": specify the
repository and file manually". Steps:

1. find a repository containing the required component (VAE/encoder) for your model;
2. "Select from another repository…" → paste `owner/repo` → "Show files";
3. check the file and verify the role in the selector (the server suggests it by name);
4. "Add to bundle" → confirmation → download together with the bundle.

For an already downloaded model on the "Models on disk" page, the manual path asks
for the repository and the file number from the list.

## 5. Licenses

The components are **third-party files from third-party repositories**. The catalog shows
the license from the HF card (`apache-2.0`, `mit`, `openrail++`, `other`), but:

- `other` does not mean "anything goes": Stability/BFL and unofficial repackers have
  their own terms (often a non-commercial license or restrictions on using results);
- some repositories are **gated**: downloading requires an HF token with an accepted
  license (this is noted in the component's catalog comment);
- by adding a "default" component you make that decision yourself: the interface
  warns about it both in the confirmation and on the model card after installation.

## 6. Technical details (for debugging)

- catalog: `GET /api/v1/image/components/catalog?family=qwen_image&roles=vae,llm`
  (data — `internal/sdbackend/components.go`, served locally, no backends needed);
- installation: `POST /api/v1/image/models/{name}/components` with body
  `{role, repo, files[], revision?, default?, modelDir?}` → `202` +
  `trackingId`; errors by code: `409 role_already_present` (response includes
  `currentFile`), `400 invalid_path` (path outside the model directory), `404
  bundle_not_found` / `component_file_not_found` (with `available` — what exists in
  the repository), `413 component_too_large` (limit 20 GiB per request), `502
  component_repo_unavailable`;
- progress/cancel — existing endpoints: `GET /api/hf/progress?bundleId=<trackingId>`,
  `POST /api/hf/cancel {"bundleId": "<trackingId>"}`;
- idempotency: a repeated call with an occupied role returns `409` without a network
  request; a file already in the directory is not downloaded again (response has `reused`).
