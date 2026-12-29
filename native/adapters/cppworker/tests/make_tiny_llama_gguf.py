#!/usr/bin/env python3
"""Generate a tiny deterministic Llama GGUF for the cppworker engine test.

The fixture is intentionally synthetic and small: one Llama layer, a 35-token
vocabulary (the 32 base tokens plus ``<``, ``|`` and ``>`` for chat role
markers), 32-wide embeddings, 4 attention heads and a 64-wide FFN. All
weight tensors are zero except the norm weights, which are one. Consequently
the forward pass produces all-zero logits and greedy sampling always selects
token 0 ("a"). That makes the engine test deterministic without depending on a
downloaded model or checked-in weights.

The model file is generated in the build/test directory. It is not production
data and must not be used as a real model. `--eos-token-id 0` produces the
second fixture used to exercise the end-of-generation stop path.
"""

from __future__ import annotations

import argparse
import sys
from pathlib import Path

import numpy as np


# Keep these in sync with the engine test assertions. The GGUF writer receives
# PyTorch-style [out, in] tensor shapes and reverses them into ggml [in, out]
# dimensions; llama.cpp therefore sees token_embd/output as [n_embd, n_vocab].
N_VOCAB = 35
N_EMBD = 32
N_LAYER = 1
N_FF = 64
N_HEAD = 4
N_HEAD_KV = 4
HEAD_DIM = N_EMBD // N_HEAD
# llama.cpp rounds the context size up to a multiple of 256. Use 256 here so a
# 256-token test context does not exceed the model's training context.
N_CTX_TRAIN = 256

TOKEN_ATTR_NORMAL = 1
TOKEN_ATTR_UNKNOWN = 2
TOKEN_ATTR_CONTROL = 3

UNK_TOKEN_ID = 28
BOS_TOKEN_ID = 29
EOS_TOKEN_ID = 30
PAD_TOKEN_ID = 31

# Token 0 is deliberately a normal token ("a"): all-zero logits make greedy
# sampling choose index 0, and a normal token detokenizes to non-empty text.
TOKENS = [chr(ord("a") + i) for i in range(26)] + [" ", "\n"] + [
    "<unk>",
    "<s>",
    "</s>",
    "<pad>",
    "<",
    "|",
    ">",
]
TOKEN_TYPES = [TOKEN_ATTR_NORMAL] * 35
TOKEN_TYPES[28] = TOKEN_ATTR_UNKNOWN
TOKEN_TYPES[29] = TOKEN_ATTR_CONTROL
TOKEN_TYPES[30] = TOKEN_ATTR_CONTROL
TOKEN_TYPES[31] = TOKEN_ATTR_CONTROL
TOKEN_SCORES = [0.0] * N_VOCAB


def build_model(output: Path, gguf_py: Path, eos_token_id: int,
                special_token_zero: bool = False,
                chat_template: str | None = None,
                sliding_window: int = 0) -> None:
    sys.path.insert(0, str(gguf_py))
    from gguf import GGUFWriter, RopeScalingType, TokenType  # noqa: PLC0415

    tokens = list(TOKENS)
    token_types = list(TOKEN_TYPES)
    if special_token_zero:
        tokens[0] = "<SPECIAL_30>"
        token_types[0] = TOKEN_ATTR_CONTROL
    if len(tokens) != N_VOCAB:
        raise RuntimeError(f"token count {len(tokens)} != vocabulary size {N_VOCAB}")
    if len(token_types) != N_VOCAB or len(TOKEN_SCORES) != N_VOCAB:
        raise RuntimeError("tokenizer metadata arrays must match the vocabulary")

    writer = GGUFWriter(output, "llama")
    writer.add_name("cppworker-tiny-llama")
    writer.add_file_type(0)  # LLAMA_FTYPE_ALL_F32

    writer.add_context_length(N_CTX_TRAIN)
    writer.add_embedding_length(N_EMBD)
    writer.add_block_count(N_LAYER)
    writer.add_feed_forward_length(N_FF)
    writer.add_head_count(N_HEAD)
    writer.add_head_count_kv(N_HEAD_KV)
    writer.add_key_length(HEAD_DIM)
    writer.add_value_length(HEAD_DIM)
    writer.add_layer_norm_rms_eps(1e-5)
    writer.add_rope_dimension_count(HEAD_DIM)
    writer.add_rope_freq_base(10000.0)
    writer.add_rope_scaling_type(RopeScalingType.NONE)
    writer.add_rope_scaling_factor(1.0)
    if sliding_window > 0:
        writer.add_sliding_window(sliding_window)
        writer.add_sliding_window_pattern([True] * N_LAYER)
    writer.add_vocab_size(N_VOCAB)

    writer.add_tokenizer_model("llama")
    writer.add_tokenizer_pre("default")
    writer.add_token_list(tokens)
    writer.add_token_scores(TOKEN_SCORES)
    writer.add_token_types(
        [TokenType(value) for value in token_types]
    )
    if chat_template:
        writer.add_chat_template(chat_template)
    writer.add_bos_token_id(BOS_TOKEN_ID)
    writer.add_eos_token_id(eos_token_id)
    writer.add_unk_token_id(UNK_TOKEN_ID)
    writer.add_pad_token_id(PAD_TOKEN_ID)
    writer.add_add_bos_token(True)
    writer.add_add_eos_token(False)
    writer.add_add_space_prefix(False)

    def zeros(shape: tuple[int, ...]) -> np.ndarray:
        return np.zeros(shape, dtype=np.float32)

    def ones(shape: tuple[int, ...]) -> np.ndarray:
        return np.ones(shape, dtype=np.float32)

    k_dim = HEAD_DIM * N_HEAD_KV
    writer.add_tensor("token_embd.weight", zeros((N_VOCAB, N_EMBD)))
    writer.add_tensor("output_norm.weight", ones((N_EMBD,)))
    writer.add_tensor("output.weight", zeros((N_VOCAB, N_EMBD)))

    writer.add_tensor("blk.0.attn_norm.weight", ones((N_EMBD,)))
    writer.add_tensor("blk.0.attn_q.weight", zeros((N_EMBD, N_EMBD)))
    writer.add_tensor("blk.0.attn_k.weight", zeros((k_dim, N_EMBD)))
    writer.add_tensor("blk.0.attn_v.weight", zeros((k_dim, N_EMBD)))
    writer.add_tensor("blk.0.attn_output.weight", zeros((N_EMBD, N_EMBD)))
    writer.add_tensor("blk.0.ffn_norm.weight", ones((N_EMBD,)))
    writer.add_tensor("blk.0.ffn_gate.weight", zeros((N_FF, N_EMBD)))
    writer.add_tensor("blk.0.ffn_down.weight", zeros((N_EMBD, N_FF)))
    writer.add_tensor("blk.0.ffn_up.weight", zeros((N_FF, N_EMBD)))

    writer.write_header_to_file()
    writer.write_kv_data_to_file()
    writer.write_tensors_to_file()
    writer.close()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--gguf-py", required=True, type=Path,
                        help="path to the llama.cpp gguf-py package directory")
    parser.add_argument("--output", required=True, type=Path,
                        help="path of the generated GGUF file")
    parser.add_argument("--eos-token-id", type=int, default=EOS_TOKEN_ID,
                        help="EOS token id (default: 30; use 0 for an EOG-stop fixture)")
    parser.add_argument("--special-token-zero", action="store_true",
                        help="make token 0 a <SPECIAL_30> control token")
    parser.add_argument("--chat-template", default=None,
                        help="optional tokenizer.chat_template for the fixture")
    parser.add_argument("--sliding-window", type=int, default=0,
                        help="optional sliding window (0 = none) for the fixture")
    args = parser.parse_args()

    gguf_py = args.gguf_py.resolve()
    if not (gguf_py / "gguf" / "__init__.py").is_file():
        print(f"gguf-py package not found under {gguf_py}", file=sys.stderr)
        return 2

    if not (0 <= args.eos_token_id < N_VOCAB):
        print("--eos-token-id must be within the vocabulary", file=sys.stderr)
        return 2

    output = args.output.resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    build_model(output, gguf_py, args.eos_token_id,
                special_token_zero=args.special_token_zero,
                chat_template=args.chat_template,
                sliding_window=args.sliding_window)
    size = output.stat().st_size
    print(f"wrote {output} ({size} bytes)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
