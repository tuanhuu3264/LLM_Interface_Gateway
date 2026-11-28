"""Print reference token counts for the Go tokenizer's golden test.

Usage:
    python golden.py <tokenizer.json> <prompts.txt> > golden.json

The reference is the Hugging Face `tokenizers` library, pinned in
tools/tokgolden/requirements.txt (`pip install -r tools/tokgolden/requirements.txt`),
so the Go code is checked against the real implementation.
The chat template below is the Qwen2.5 template with add_generation_prompt=true
and no tools; keep it identical to RenderQwenChat in the Go package.
"""

import json
import sys

from tokenizers import Tokenizer

DEFAULT_SYSTEM = "You are Qwen, created by Alibaba Cloud. You are a helpful assistant."


def render_chat(user_text: str) -> str:
    return (
        "<|im_start|>system\n" + DEFAULT_SYSTEM + "<|im_end|>\n"
        "<|im_start|>user\n" + user_text + "<|im_end|>\n"
        "<|im_start|>assistant\n"
    )


def main() -> None:
    tok_path, prompts_path = sys.argv[1], sys.argv[2]
    tok = Tokenizer.from_file(tok_path)
    rows = []
    with open(prompts_path, encoding="utf-8") as f:
        for line in f:
            text = line.rstrip("\n")
            if not text:
                continue
            rows.append(
                {
                    "text": text,
                    "text_tokens": len(tok.encode(text, add_special_tokens=False).ids),
                    "prompt_tokens": len(
                        tok.encode(render_chat(text), add_special_tokens=False).ids
                    ),
                }
            )
    # ASCII-only JSON so the output does not depend on the console encoding.
    json.dump(rows, sys.stdout, ensure_ascii=True)
    sys.stdout.write("\n")


if __name__ == "__main__":
    main()
