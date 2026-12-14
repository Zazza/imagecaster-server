#!/usr/bin/env python
"""Remap ai-toolkit Qwen-Image 2.1 LoRA keys for sd.cpp.

ai-toolkit saves the SwiGLU feed-forward adapters under the fused module name
`transformer_blocks.N.img_mlp.gate_up` ([gate; up] row-concatenated, in==out of
the fused projection). sd.cpp stores the same feed-forward as the split pair
`img_mlp.gate_layer` (gate) + `img_mlp.proj` (up), so it cannot match the fused
keys and silently skips them (320/384 applied).

This script splits `img_mlp.gate_up.lora_B` rows into gate_layer/proj halves
and duplicates the shared `lora_A`, producing keys sd.cpp accepts:
  img_mlp.gate_up.lora_A.weight -> img_mlp.gate_layer.lora_A.weight
                                + img_mlp.proj.lora_A.weight
  img_mlp.gate_up.lora_B.weight -> img_mlp.gate_layer.lora_B.weight (rows [0:mid])
                                + img_mlp.proj.lora_B.weight    (rows [mid:])
  img_mlp.out.* stays as is (already matches).

Usage: remap_qwen_lora.py <file.safetensors>  (writes <file>.bak first)
"""
import json
import re
import shutil
import sys

from safetensors.torch import load_file, save_file


def remap(path):
    tensors = load_file(path)
    out = {}
    added = 0
    for key, t in tensors.items():
        m = re.match(r"(.*)img_mlp\.gate_up\.lora_A\.weight$", key)
        if m:
            prefix = m.group(1)
            out[prefix + "img_mlp.gate_layer.lora_A.weight"] = t
            out[prefix + "img_mlp.proj.lora_A.weight"] = t.clone()
            added += 1
            continue
        m = re.match(r"(.*)img_mlp\.gate_up\.lora_B\.weight$", key)
        if m:
            prefix = m.group(1)
            mid = t.shape[0] // 2
            out[prefix + "img_mlp.gate_layer.lora_B.weight"] = t[:mid].clone()
            out[prefix + "img_mlp.proj.lora_B.weight"] = t[mid:].clone()
            added += 1
            continue
        out[key] = t
    shutil.copy2(path, path + ".bak-diffusers-keys")
    save_file(out, path)
    print(f"tensors: {len(tensors)} -> {len(out)} (gate_up pairs split: {added})")


if __name__ == "__main__":
    remap(sys.argv[1])
